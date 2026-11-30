package base

import (
	"testing"

	"client-plugin/config"
	"client-plugin/util"
)

func TestExtractGCPFromInterface(t *testing.T) {
	logger := testLogger()
	gcp := ExtractGCPFromInterface(map[string]interface{}{
		"bucket_name": "bkt", "token": "tok",
	}, "t", logger)
	if gcp == nil || gcp.BucketName != "bkt" || gcp.Token != "tok" {
		t.Fatalf("unexpected: %+v", gcp)
	}

	// Unmarshalable input must return nil.
	if got := ExtractGCPFromInterface(make(chan int), "t", logger); got != nil {
		t.Fatalf("expected nil for unmarshalable input, got %+v", got)
	}
}

func TestExtractAWSFromInterface(t *testing.T) {
	logger := testLogger()
	valid := map[string]interface{}{
		"bucketName": "bkt", "region": "us-east-1",
		"accessKey": "ak", "secretKey": "sk",
		"endpoint": "http://127.0.0.1:9000", "usePathStyle": true,
	}
	awsCfg := ExtractAWSFromInterface(valid, "t", logger)
	if awsCfg == nil || awsCfg.BucketName != "bkt" || !awsCfg.UsePathStyle ||
		awsCfg.Endpoint != "http://127.0.0.1:9000" {
		t.Fatalf("unexpected: %+v", awsCfg)
	}

	if got := ExtractAWSFromInterface(nil, "t", logger); got != nil {
		t.Fatal("nil input should return nil")
	}
	// Missing required field (secretKey) must be rejected.
	delete(valid, "secretKey")
	if got := ExtractAWSFromInterface(valid, "t", logger); got != nil {
		t.Fatalf("missing secretKey should return nil, got %+v", got)
	}
	if got := ExtractAWSFromInterface(make(chan int), "t", logger); got != nil {
		t.Fatal("unmarshalable input should return nil")
	}
}

func TestExtractChunkFromInterface(t *testing.T) {
	logger := testLogger()
	ck := ExtractChunkFromInterface(map[string]interface{}{
		"upload": "http://u", "merge": "http://m",
	}, "t", logger)
	if ck == nil || ck.Upload != "http://u" || ck.Merge != "http://m" {
		t.Fatalf("unexpected: %+v", ck)
	}
	if got := ExtractChunkFromInterface(nil, "t", logger); got != nil {
		t.Fatal("nil input should return nil")
	}
	if got := ExtractChunkFromInterface(make(chan int), "t", logger); got != nil {
		t.Fatal("unmarshalable input should return nil")
	}
}

func TestInitInterfaceSourceBranches(t *testing.T) {
	logger := testLogger()
	oldCfg := config.Current
	config.Current = &config.Config{}
	t.Cleanup(func() { config.Current = oldCfg })

	cases := []struct {
		name    string
		source  StorageEndpoint
		wantNil bool
	}{
		{"local", StorageEndpoint{Type: util.LocalDisk}, false},
		{"gcs", StorageEndpoint{Type: util.GCSCloud, Params: map[string]interface{}{"bucket_name": "bkt"}}, false},
		{"s3", StorageEndpoint{Type: util.S3Cloud, Params: map[string]interface{}{
			"bucketName": "bkt", "region": "r", "accessKey": "ak", "secretKey": "sk",
		}}, false},
		{"s3 missing fields", StorageEndpoint{Type: util.S3Cloud, Params: map[string]interface{}{"bucketName": "bkt"}}, true},
		{"gcs nil interface", StorageEndpoint{Type: util.GCSCloud}, false}, // zero-value GCP extracted
		{"unsupported", StorageEndpoint{Type: "unknown"}, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			us := UploadStruct{Proxy: Proxy{LocalDir: t.TempDir()}, Source: c.source}
			fileOps := InitInterface(false, us, "t", logger)
			if c.wantNil {
				if fileOps.GetFileSize != nil || fileOps.DownloadFile != nil {
					t.Fatal("expected nil read interfaces")
				}
				return
			}
			if fileOps.GetFileSize == nil || fileOps.DownloadFile == nil {
				t.Fatal("expected initialized read interfaces")
			}
		})
	}
}

func TestInitInterfaceDestBranches(t *testing.T) {
	logger := testLogger()
	oldCfg := config.Current
	config.Current = &config.Config{}
	t.Cleanup(func() { config.Current = oldCfg })

	chunkIface := map[string]interface{}{"upload": "http://u", "merge": "http://m"}
	for _, directMode := range []bool{true, false} {
		for _, dest := range []StorageEndpoint{
			{Type: util.RemoteDisk, Params: chunkIface},
			{Type: util.GCSCloud, Params: map[string]interface{}{"bucket_name": "bkt"}},
			{Type: util.S3Cloud, Params: map[string]interface{}{
				"bucketName": "bkt", "region": "r", "accessKey": "ak", "secretKey": "sk",
			}},
		} {
			us := UploadStruct{
				Proxy:  Proxy{LocalDir: t.TempDir()},
				Source: StorageEndpoint{Type: util.LocalDisk},
				Dest:   dest,
			}
			fileOps := InitInterface(directMode, us, "t", logger)
			if fileOps.UploadFile == nil || fileOps.ComposeFile == nil {
				t.Errorf("directMode=%v dest=%s: upload/compose not initialized", directMode, dest.Type)
			}
		}
	}

	// Unsupported dest keeps read interfaces but leaves upload/compose nil.
	us := UploadStruct{
		Proxy:  Proxy{LocalDir: t.TempDir()},
		Source: StorageEndpoint{Type: util.LocalDisk},
		Dest:   StorageEndpoint{Type: "unknown"},
	}
	fileOps := InitInterface(false, us, "t", logger)
	if fileOps.GetFileSize == nil || fileOps.UploadFile != nil || fileOps.ComposeFile != nil {
		t.Fatal("unsupported dest should keep read interfaces only")
	}
}
