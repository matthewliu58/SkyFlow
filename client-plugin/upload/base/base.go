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

type End struct {
	Type      string      `json:"type" form:"type"` // Source type
	Interface interface{} `json:"interface" form:"interface"`
}

type UploadStruct struct {
	User      User      `json:"user" form:"user"`
	File      File      `json:"file" form:"file"`
	Proxy     Proxy     `json:"proxy" form:"proxy"`
	Source    End       `json:"source" form:"source"`
	Dest      End       `json:"dest" form:"dest"`
	EndPoints EndPoints `json:"end_points" form:"end_points"`
}

type GetFileSizeInterface interface {
	GetFileSize(ctx context.Context, filename string, pre string, logger *slog.Logger) (int64, error)
}

type ComposeFileInterface interface {
	ComposeFile(ctx context.Context, objectName string, parts []string, pre string, logger *slog.Logger) error
}

type DownloadFileInterface interface {
	DownloadFile(ctx context.Context, filename string, newFilename string, start int64,
		length int64, bs string, inMemory bool, pre string, logger *slog.Logger) (io.ReadCloser, error)
}

type UploadFileInterface interface {
	UploadFile(ctx context.Context, objectName string, contentLength int64, hops string, rateLimiter *rate.Limiter,
		reader io.ReadCloser, inMemory bool, pre string, logger *slog.Logger) error
}

type FileOperateInterfaces struct {
	GetFileSize  GetFileSizeInterface  // Get file size interface
	ComposeFile  ComposeFileInterface  // File compose interface
	DownloadFile DownloadFileInterface // File download interface
	UploadFile   UploadFileInterface   // File upload interface
}

// InitInterface Initialize file operation interfaces
func InitInterface(clientB bool, us UploadStruct, pre string, logger *slog.Logger) FileOperateInterfaces {
	var fo FileOperateInterfaces

	// Step 1: Initialize read/download interfaces (branch by Source.Type)
	switch us.Source.Type {
	case util.GCSCLoud:
		gcp_ := ExtractGCPFromInterface(us.Source.Interface, pre, logger)
		if gcp_ == nil {
			return fo
		}
		fo.GetFileSize = gcs.NewGetSize(gcp_.BucketName, config.Config_.GCPServiceAccount, pre, logger)
		fo.DownloadFile = gcs.NewDownload(us.Proxy.LocalDir, gcp_.BucketName, config.Config_.GCPServiceAccount, pre, logger)

	case util.S3Cloud:
		aws_ := ExtractAWSFromInterface(us.Source.Interface, pre, logger)
		if aws_ == nil {
			logger.Error("Extract AWS Source Interface failed", slog.String("pre", pre))
			return fo
		}
		fo.GetFileSize = s3.NewGetSize(aws_.BucketName, aws_.Region,
			aws_.AccessKey, aws_.SecretKey, aws_.Endpoint, aws_.UsePathStyle, pre, logger)
		fo.DownloadFile = s3.NewDownload(us.Proxy.LocalDir, aws_.BucketName, aws_.Region,
			aws_.AccessKey, aws_.SecretKey, aws_.Endpoint, aws_.UsePathStyle, pre, logger)

	case util.LocalDisk:
		fo.GetFileSize = local.NewGetSize(us.Proxy.LocalDir, pre, logger)
		fo.DownloadFile = local.NewDownload(us.Proxy.LocalDir, pre, logger)

	case util.RemoteDisk:
		sd := ExtractSourceDiskFromInterface(us.Source.Interface, pre, logger)
		if sd == nil {
			return fo
		}
		fo.GetFileSize = remote.NewGetSize(sd.User, sd.Host, sd.Password, sd.RemoteDir, pre, logger)
		fo.DownloadFile = remote.NewDownload(sd.User, sd.Host, sd.Password, sd.RemoteDir, us.Proxy.LocalDir, pre, logger)

	// Optional: Add default branch for better fault tolerance
	default:
		logger.Warn("Unsupported Source.Type", slog.String("pre", pre), slog.String("type", string(us.Source.Type)))
		return fo
	}

	// Step 2: Initialize upload/compose interfaces (branch by Dest.Type)
	switch us.Dest.Type {
	case util.GCSCLoud:
		gcp_ := ExtractGCPFromInterface(us.Dest.Interface, pre, logger)
		if gcp_ == nil {
			return fo
		}
		if clientB {
			fo.UploadFile = gcsclient.NewUpload(us.Proxy.LocalDir, gcp_.BucketName, config.Config_.GCPServiceAccount, pre, logger)
			fo.ComposeFile = gcs.NewCompose(gcp_.BucketName, config.Config_.GCPServiceAccount, pre, logger)
		} else {
			fo.UploadFile = gcs.NewUpload(us.Proxy.LocalDir, gcp_.BucketName, gcp_.Token, config.Config_.GCPServiceAccount, pre, logger)
			fo.ComposeFile = gcs.NewCompose(gcp_.BucketName, config.Config_.GCPServiceAccount, pre, logger)
		}

	case util.S3Cloud:
		aws_ := ExtractAWSFromInterface(us.Dest.Interface, pre, logger)
		if aws_ == nil {
			logger.Error("Extract AWS Dest Interface failed", slog.String("pre", pre))
			return fo
		}
		if clientB {
			fo.UploadFile = s3client.NewUpload(us.Proxy.LocalDir, aws_.BucketName, aws_.Region,
				aws_.AccessKey, aws_.SecretKey, aws_.Endpoint, aws_.UsePathStyle, pre, logger)
			fo.ComposeFile = s3.NewCompose(aws_.BucketName, aws_.Region,
				aws_.AccessKey, aws_.SecretKey, aws_.Endpoint, aws_.UsePathStyle, pre, logger)
		} else {
			fo.UploadFile = s3.NewUpload(us.Proxy.LocalDir, aws_.BucketName, aws_.Region,
				aws_.AccessKey, aws_.SecretKey, aws_.Endpoint, aws_.UsePathStyle, pre, logger)
			fo.ComposeFile = s3.NewCompose(aws_.BucketName, aws_.Region,
				aws_.AccessKey, aws_.SecretKey, aws_.Endpoint, aws_.UsePathStyle, pre, logger)
		}

	case util.RemoteDisk:
		ck_ := ExtractChunkFromInterface(us.Dest.Interface, pre, logger)
		if ck_ == nil {
			return fo
		}
		if clientB {
			fo.UploadFile = remoteclient.NewUpload(ck_.Upload, us.Proxy.LocalDir, pre, logger)
			fo.ComposeFile = remote.NewCompose(ck_.Merge, true, pre, logger)
		} else {
			fo.UploadFile = remote.NewUpload(us.Proxy.LocalDir, ck_.Upload, pre, logger)
			fo.ComposeFile = remote.NewCompose(ck_.Merge, true, pre, logger)
		}

	// Optional: Add default branch for better fault tolerance
	default:
		logger.Warn("Unsupported Dest.Type", slog.String("pre", pre), slog.String("type", string(us.Dest.Type)))
		// Don't return here, keep initialized GetFileSize/DownloadFile
	}

	return fo
}
