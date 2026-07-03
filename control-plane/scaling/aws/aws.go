package aws

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/ec2"
	"github.com/aws/aws-sdk-go-v2/service/ec2/types"
	"github.com/aws/smithy-go"
)

const (
	Debian12AmiID       = "ami-0d985f0b838479990"
	DefaultInstanceType = types.InstanceTypeT2Micro
	DefaultVolumeSize   = int32(10)
	//Timeout             = 30 * time.Second
)

type AWSConfig struct {
	Region       string `json:"region"`       // AWS region (e.g., us-east-1)
	AccessKey    string `json:"accessKey"`    // AWS Access Key ID
	SecretKey    string `json:"secretKey"`    // AWS Secret Access Key
	InstanceType string `json:"instanceType"` // Instance type (optional, default t2.micro)
	//SSHKeyName   string `json:"sshKeyName"`   // AWS EC2 key pair name (create in console beforehand)
}

type ScalingOperate struct {
	region       string             // AWS region
	accessKey    string             // Access Key ID
	secretKey    string             // Secret Access Key
	instanceType types.InstanceType // Instance type
	sshKeyName   string             // SSH key pair name
	amiID        string             // Image ID
	volumeSize   int32              // Disk size
	ec2Client    *ec2.Client        // EC2 client
}

// CreateVM creates AWS EC2 instance (implements OperateInterface)
func (as *ScalingOperate) CreateVM(
	ctx context.Context,
	vmName string,
	pre string,
	logger *slog.Logger,
) (interface{}, error) {
	// Initialize EC2 client
	if as.ec2Client == nil {
		client, err := as.initEC2Client(ctx)
		if err != nil {
			logger.Error("Failed to initialize AWS EC2 client", slog.String("pre", pre), "error", err)
			return nil, err
		}
		as.ec2Client = client
	}

	// Build create instance request
	input := &ec2.RunInstancesInput{
		// Basic configuration
		ImageId:      aws.String(as.amiID),
		InstanceType: as.instanceType,
		MinCount:     aws.Int32(1),
		MaxCount:     aws.Int32(1),
		// Disk configuration
		BlockDeviceMappings: []types.BlockDeviceMapping{
			{
				DeviceName: aws.String("/dev/sda1"),
				Ebs: &types.EbsBlockDevice{
					VolumeSize:          aws.Int32(as.volumeSize),
					DeleteOnTermination: aws.Bool(true),
					VolumeType:          types.VolumeTypeGp2,
				},
			},
		},
		// SSH key pair
		KeyName: aws.String(as.sshKeyName),
		// Network configuration: assign public IP
		NetworkInterfaces: []types.InstanceNetworkInterfaceSpecification{
			{
				AssociatePublicIpAddress: aws.Bool(true),
				DeviceIndex:              aws.Int32(0),
				Groups:                   []string{}, // Use default security group
				SubnetId:                 nil,        // Use default subnet
			},
		},
		// Tags: set instance name
		TagSpecifications: []types.TagSpecification{
			{
				ResourceType: types.ResourceTypeInstance,
				Tags: []types.Tag{
					{
						Key:   aws.String("Name"),
						Value: aws.String(vmName),
					},
				},
			},
		},
	}

	// Send create request
	result, err := as.ec2Client.RunInstances(ctx, input)
	if err != nil {
		// Parse AWS error
		var apiErr smithy.APIError
		if errors.As(err, &apiErr) {
			err = fmt.Errorf("AWS API error: %s - %s", apiErr.ErrorCode(), apiErr.ErrorMessage())
		}
		logger.Error("Failed to create AWS EC2 instance",
			slog.String("pre", pre),
			slog.String("vmName", vmName),
			slog.String("region", as.region),
			"error", err)
		return nil, err
	}

	// Get instance ID
	instanceID := aws.ToString(result.Instances[0].InstanceId)
	logger.Info("AWS EC2 instance created successfully",
		slog.String("pre", pre),
		slog.String("vmName", vmName),
		slog.String("instanceID", instanceID),
		slog.String("status", string(result.Instances[0].State.Name)),
	)

	return instanceID, nil
}

// GetVMPublicIP gets AWS EC2 instance public IP (implements OperateInterface)
// Note: vmName parameter passes instance ID (aligned with Vultr logic)
func (as *ScalingOperate) GetVMPublicIP(
	ctx context.Context,
	vmName string, // Actually passes instanceID
	pre string,
	logger *slog.Logger,
) (string, error) {
	// Initialize EC2 client
	if as.ec2Client == nil {
		client, err := as.initEC2Client(ctx)
		if err != nil {
			logger.Error("Failed to initialize AWS EC2 client", slog.String("pre", pre), "error", err)
			return "", err
		}
		as.ec2Client = client
	}

	// Build query instance request
	input := &ec2.DescribeInstancesInput{
		InstanceIds: []string{vmName}, // vmName = instanceID
	}

	// Send query request
	result, err := as.ec2Client.DescribeInstances(ctx, input)
	if err != nil {
		var apiErr smithy.APIError
		if errors.As(err, &apiErr) {
			err = fmt.Errorf("AWS API error: %s - %s", apiErr.ErrorCode(), apiErr.ErrorMessage())
		}
		logger.Error("Failed to query AWS EC2 instance",
			slog.String("pre", pre),
			slog.String("instanceID", vmName),
			slog.String("region", as.region),
			"error", err)
		return "", err
	}

	// Parse public IP
	if len(result.Reservations) == 0 || len(result.Reservations[0].Instances) == 0 {
		return "", fmt.Errorf("instance ID %s does not exist", vmName)
	}
	instance := result.Reservations[0].Instances[0]
	publicIP := aws.ToString(instance.PublicIpAddress)

	if publicIP == "" {
		return "", fmt.Errorf("instance %s has no public IP assigned", vmName)
	}

	logger.Info("Retrieved AWS EC2 instance public IP",
		slog.String("pre", pre),
		slog.String("instanceID", vmName),
		slog.String("ip", publicIP),
		slog.String("status", string(instance.State.Name)),
	)

	return publicIP, nil
}

// DeleteVM deletes AWS EC2 instance (implements OperateInterface)
// Note: vmName parameter passes instance ID
func (as *ScalingOperate) DeleteVM(
	ctx context.Context,
	vmName string, // Actually passes instanceID
	pre string,
	logger *slog.Logger,
) error {
	// Initialize EC2 client
	if as.ec2Client == nil {
		client, err := as.initEC2Client(ctx)
		if err != nil {
			logger.Error("Failed to initialize AWS EC2 client", slog.String("pre", pre), "error", err)
			return err
		}
		as.ec2Client = client
	}

	// Build delete instance request
	input := &ec2.TerminateInstancesInput{
		InstanceIds: []string{vmName}, // vmName = instanceID
	}

	// Send delete request
	result, err := as.ec2Client.TerminateInstances(ctx, input)
	if err != nil {
		var apiErr smithy.APIError
		if errors.As(err, &apiErr) {
			err = fmt.Errorf("AWS API error: %s - %s", apiErr.ErrorCode(), apiErr.ErrorMessage())
		}
		logger.Error("Failed to delete AWS EC2 instance",
			slog.String("pre", pre),
			slog.String("instanceID", vmName),
			slog.String("region", as.region),
			"error", err)
		return err
	}

	// Parse deletion status
	if len(result.TerminatingInstances) > 0 {
		instance := result.TerminatingInstances[0]
		logger.Info("AWS EC2 instance deleted successfully",
			slog.String("pre", pre),
			slog.String("instanceID", aws.ToString(instance.InstanceId)),
			slog.String("previousStatus", string(instance.PreviousState.Name)),
			slog.String("currentStatus", string(instance.CurrentState.Name)),
		)
	}

	return nil
}

// initEC2Client initializes EC2 client
func (as *ScalingOperate) initEC2Client(ctx context.Context) (*ec2.Client, error) {

	// 1. Custom HTTP client (pure Go standard library, no SDK middleware, absolutely stable)
	httpClient := &http.Client{
		Timeout: 1 * time.Minute, // Global timeout: covers connection, TLS, read, and response phases
		Transport: &http.Transport{ // Fine-grained timeouts (optional, further ensures stability)
			DialContext: (&net.Dialer{
				Timeout:   15 * time.Second, // TCP connection timeout
				KeepAlive: 30 * time.Second,
			}).DialContext,
			TLSHandshakeTimeout:   10 * time.Second, // TLS handshake timeout
			ResponseHeaderTimeout: 10 * time.Second, // Response header timeout
		},
	}

	// 2. Build AWS config (keep only "must-have" items, remove all optional error-prone configs)
	cfg, err := config.LoadDefaultConfig(ctx,
		config.WithRegion(as.region), // Region (required)
		// Credentials config (required)
		config.WithCredentialsProvider(aws.CredentialsProviderFunc(func(ctx context.Context) (aws.Credentials, error) {
			return aws.Credentials{
				AccessKeyID:     as.accessKey,
				SecretAccessKey: as.secretKey,
				Source:          "custom-config",
			}, nil
		})),
		// HTTP client (with timeout, core)
		config.WithHTTPClient(httpClient),
	)
	if err != nil {
		return nil, fmt.Errorf("failed to load AWS config: %w", err)
	}

	// 3. Create EC2 client (minimal version, SDK default config)
	ec2Client := ec2.NewFromConfig(cfg)

	return ec2Client, nil
}

// NewScalingOperate initializes AWS operation struct (aligned with GCP/Vultr's NewScalingOperate)
func NewScalingOperate(
	awsCfg *AWSConfig,
	sshKey string, // Compatible with GCP's sshKey parameter (AWS uses SSHKeyName from config)
	pre string,
	logger *slog.Logger,
) *ScalingOperate {
	// Parse instance type (default t2.micro)
	instanceType := DefaultInstanceType
	if awsCfg.InstanceType != "" {
		instanceType = types.InstanceType(awsCfg.InstanceType)
	}

	// Initialize operation struct
	so := &ScalingOperate{
		region:       awsCfg.Region,
		accessKey:    awsCfg.AccessKey,
		secretKey:    awsCfg.SecretKey,
		instanceType: instanceType,
		sshKeyName:   sshKey,
		amiID:        Debian12AmiID,
		volumeSize:   DefaultVolumeSize,
		ec2Client:    nil, // Lazy initialization of client
	}

	logger.Info("NewAWSScalingOperate", slog.String("pre", pre), slog.Any("ScalingOperate", *so))
	return so
}

func ExtractAWSFromInterface(data string) (*AWSConfig, error) {
	if data == "" {
		return nil, errors.New("input JSON string is empty")
	}

	config := &AWSConfig{}
	if err := json.Unmarshal([]byte(data), config); err != nil {
		return nil, fmt.Errorf("failed to parse AWS config: %w", err)
	}

	// Basic validation
	if config.Region == "" {
		return nil, errors.New("AWS Region cannot be empty")
	}
	if config.AccessKey == "" {
		return nil, errors.New("AWS AccessKey cannot be empty")
	}
	if config.SecretKey == "" {
		return nil, errors.New("AWS SecretKey cannot be empty")
	}
	//if config.SSHKeyName == "" {
	//	return nil, errors.New("AWS SSHKeyName cannot be empty")
	//}

	return config, nil
}
