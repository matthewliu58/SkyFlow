package base

import (
	"client-plugin/config"
	"client-plugin/upload/gcs"
	gcsclient "client-plugin/upload/gcs-client"
	"client-plugin/upload/local"
	"client-plugin/upload/remote"
	remoteclient "client-plugin/upload/remote-client"
	"client-plugin/upload/s3"
	s3client "client-plugin/upload/s3-client"
	"client-plugin/util"
	"context"
	"io"
	"log/slog"

	"golang.org/x/time/rate"
)

type EndPoint struct {
	IP       string `json:"ip"`
	Provider string `json:"provider"`
	Region   string `json:"region"`
	ID       string `json:"id"`
}

type EndPoints struct {
	Source EndPoint `json:"source"`
	Dest   EndPoint `json:"dest"`
}

type User struct {
	Username string `json:"username" form:"username"` // Client username
	Priority int    `json:"priority" form:"priority"` // Priority level
}

type File struct {
	FileName    string `json:"file_name" form:"file_name"`         // Source file name (e.g., test.zip)
	FileStart   int64  `json:"file_start" form:"file_start"`       // File start offset (bytes, default 0)
	FileLength  int64  `json:"file_length" form:"file_length"`     // File transfer length (bytes, 0=entire file)
	NewFileName string `json:"new_file_name" form:"new_file_name"` // Destination file name
}

type Proxy struct {
	LocalDir string `json:"local_dir" form:"local_dir"`
}

type StorageEndpoint struct {
	Type   string      `json:"type" form:"type"` // Source type
	Params interface{} `json:"interface" form:"interface"`
}

type UploadStruct struct {
	User      User            `json:"user" form:"user"`
	File      File            `json:"file" form:"file"`
	Proxy     Proxy           `json:"proxy" form:"proxy"`
	Source    StorageEndpoint `json:"source" form:"source"`
	Dest      StorageEndpoint `json:"dest" form:"dest"`
	EndPoints EndPoints       `json:"end_points" form:"end_points"`
}

type GetFileSizeInterface interface {
	GetFileSize(ctx context.Context, filename string, logPrefix string, logger *slog.Logger) (int64, error)
}

type ComposeFileInterface interface {
	ComposeFile(ctx context.Context, objectName string, parts []string, logPrefix string, logger *slog.Logger) error
}

type DownloadFileInterface interface {
	DownloadFile(ctx context.Context, filename string, newFilename string, start int64,
		length int64, bs string, inMemory bool, logPrefix string, logger *slog.Logger) (io.ReadCloser, error)
}

type UploadFileInterface interface {
	UploadFile(ctx context.Context, objectName string, contentLength int64, hops string, rateLimiter *rate.Limiter,
		reader io.ReadCloser, inMemory bool, logPrefix string, logger *slog.Logger) error
}

type FileOperateInterfaces struct {
	GetFileSize  GetFileSizeInterface  // Get file size interface
	ComposeFile  ComposeFileInterface  // File compose interface
	DownloadFile DownloadFileInterface // File download interface
	UploadFile   UploadFileInterface   // File upload interface
}

// InitInterface Initialize file operation interfaces
func InitInterface(directMode bool, us UploadStruct, logPrefix string, logger *slog.Logger) FileOperateInterfaces {
	var fileOps FileOperateInterfaces

	// Step 1: Initialize read/download interfaces (branch by Source.Type)
	switch us.Source.Type {
	case util.GCSCloud:
		gcpCfg := ExtractGCPFromInterface(us.Source.Params, logPrefix, logger)
		if gcpCfg == nil {
			return fileOps
		}
		fileOps.GetFileSize = gcs.NewGetSize(gcpCfg.BucketName, config.Current.GCPServiceAccount, logPrefix, logger)
		fileOps.DownloadFile = gcs.NewDownload(us.Proxy.LocalDir, gcpCfg.BucketName, config.Current.GCPServiceAccount, logPrefix, logger)

	case util.S3Cloud:
		awsCfg := ExtractAWSFromInterface(us.Source.Params, logPrefix, logger)
		if awsCfg == nil {
			logger.Error("Extract AWS Source Params failed", slog.String("pre", logPrefix))
			return fileOps
		}
		fileOps.GetFileSize = s3.NewGetSize(awsCfg.BucketName, awsCfg.Region,
			awsCfg.AccessKey, awsCfg.SecretKey, awsCfg.Endpoint, awsCfg.UsePathStyle, logPrefix, logger)
		fileOps.DownloadFile = s3.NewDownload(us.Proxy.LocalDir, awsCfg.BucketName, awsCfg.Region,
			awsCfg.AccessKey, awsCfg.SecretKey, awsCfg.Endpoint, awsCfg.UsePathStyle, logPrefix, logger)

	case util.LocalDisk:
		fileOps.GetFileSize = local.NewGetSize(us.Proxy.LocalDir, logPrefix, logger)
		fileOps.DownloadFile = local.NewDownload(us.Proxy.LocalDir, logPrefix, logger)

	case util.RemoteDisk:
		srcDisk := ExtractSourceDiskFromInterface(us.Source.Params, logPrefix, logger)
		if srcDisk == nil {
			return fileOps
		}
		fileOps.GetFileSize = remote.NewGetSize(srcDisk.User, srcDisk.SSHAddr(), srcDisk.Password, srcDisk.RemoteDir, logPrefix, logger)
		fileOps.DownloadFile = remote.NewDownload(srcDisk.User, srcDisk.SSHAddr(), srcDisk.Password, srcDisk.RemoteDir, us.Proxy.LocalDir, logPrefix, logger)

	// Optional: Add default branch for better fault tolerance
	default:
		logger.Warn("Unsupported Source.Type", slog.String("pre", logPrefix), slog.String("type", string(us.Source.Type)))
		return fileOps
	}

	// Step 2: Initialize upload/compose interfaces (branch by Dest.Type)
	switch us.Dest.Type {
	case util.GCSCloud:
		gcpCfg := ExtractGCPFromInterface(us.Dest.Params, logPrefix, logger)
		if gcpCfg == nil {
			return fileOps
		}
		if directMode {
			fileOps.UploadFile = gcsclient.NewUpload(us.Proxy.LocalDir, gcpCfg.BucketName, config.Current.GCPServiceAccount, logPrefix, logger)
			fileOps.ComposeFile = gcs.NewCompose(gcpCfg.BucketName, config.Current.GCPServiceAccount, logPrefix, logger)
		} else {
			fileOps.UploadFile = gcs.NewUpload(us.Proxy.LocalDir, gcpCfg.BucketName, gcpCfg.Token, config.Current.GCPServiceAccount, logPrefix, logger)
			fileOps.ComposeFile = gcs.NewCompose(gcpCfg.BucketName, config.Current.GCPServiceAccount, logPrefix, logger)
		}

	case util.S3Cloud:
		awsCfg := ExtractAWSFromInterface(us.Dest.Params, logPrefix, logger)
		if awsCfg == nil {
			logger.Error("Extract AWS Dest Params failed", slog.String("pre", logPrefix))
			return fileOps
		}
		composeMode := ""
		if config.Current != nil {
			composeMode = config.Current.S3ComposeMode
		}
		if directMode {
			fileOps.UploadFile = s3client.NewUpload(us.Proxy.LocalDir, awsCfg.BucketName, awsCfg.Region,
				awsCfg.AccessKey, awsCfg.SecretKey, awsCfg.Endpoint, awsCfg.UsePathStyle, logPrefix, logger)
		} else {
			fileOps.UploadFile = s3.NewUpload(us.Proxy.LocalDir, awsCfg.BucketName, awsCfg.Region,
				awsCfg.AccessKey, awsCfg.SecretKey, awsCfg.Endpoint, awsCfg.UsePathStyle, logPrefix, logger)
		}
		// Both modes share the same merge entry point; s3_compose_mode decides
		// between server-side UploadPartCopy and the legacy client-side merge.
		fileOps.ComposeFile = s3.NewComposeWithMode(composeMode, awsCfg.BucketName, awsCfg.Region,
			awsCfg.AccessKey, awsCfg.SecretKey, awsCfg.Endpoint, awsCfg.UsePathStyle, logPrefix, logger)

	case util.RemoteDisk:
		chunkCfg := ExtractChunkFromInterface(us.Dest.Params, logPrefix, logger)
		if chunkCfg == nil {
			return fileOps
		}
		if directMode {
			fileOps.UploadFile = remoteclient.NewUpload(chunkCfg.Upload, us.Proxy.LocalDir, logPrefix, logger)
			fileOps.ComposeFile = remote.NewCompose(chunkCfg.Merge, true, logPrefix, logger)
		} else {
			fileOps.UploadFile = remote.NewUpload(us.Proxy.LocalDir, chunkCfg.Upload, logPrefix, logger)
			fileOps.ComposeFile = remote.NewCompose(chunkCfg.Merge, true, logPrefix, logger)
		}

	// Optional: Add default branch for better fault tolerance
	default:
		logger.Warn("Unsupported Dest.Type", slog.String("pre", logPrefix), slog.String("type", string(us.Dest.Type)))
		// Don't return here, keep initialized GetFileSize/DownloadFile
	}

	return fileOps
}
