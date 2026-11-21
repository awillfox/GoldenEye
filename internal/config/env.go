package config

import (
	"fmt"
	"os"
	"strings"

	"github.com/spf13/viper"
)

// Env holds values loaded from .env / environment variables.
// These are infrastructure/secret values set at deploy time and never written back.
type Env struct {
	Port           int    `mapstructure:"PORT"`
	PSQLURL        string `mapstructure:"PSQL_URL"`
	MasterKey      string `mapstructure:"MASTER_KEY"`
	AdminUser      string `mapstructure:"ADMIN_USER"`
	AdminPass      string `mapstructure:"ADMIN_PASS"`
	RecordingsDir  string `mapstructure:"RECORDINGS_DIR"`
	MediamtxAPI    string `mapstructure:"MEDIAMTX_API"`
	MediamtxHLS    string `mapstructure:"MEDIAMTX_HLS"`
	MediamtxWebRTC string `mapstructure:"MEDIAMTX_WEBRTC"`
	MediamtxRTSP   string `mapstructure:"MEDIAMTX_RTSP"`

	// S3 copy of recordings. Disabled when S3Bucket is empty.
	S3Endpoint  string `mapstructure:"S3_ENDPOINT"`
	S3Region    string `mapstructure:"S3_REGION"`
	S3Bucket    string `mapstructure:"S3_BUCKET"`
	S3AccessKey string `mapstructure:"S3_ACCESS_KEY"`
	S3SecretKey string `mapstructure:"S3_SECRET_KEY"`

	// PreviewVAAPIDevice is a VA-API render node (for example
	// /dev/dri/renderD128). When set, the live-preview transcode decodes and
	// encodes on the GPU instead of with libx264 on the CPU. Empty = CPU.
	PreviewVAAPIDevice string `mapstructure:"PREVIEW_VAAPI_DEVICE"`
}

// S3Enabled reports whether recordings are copied to S3.
func (e *Env) S3Enabled() bool { return e.S3Bucket != "" }

// LoadEnv loads config from .env file (if present) then environment variables.
// Environment variables always win over .env file values.
func LoadEnv() (*Env, error) {
	v := viper.New()

	// Try to read .env from working directory.
	v.SetConfigFile(".env")
	v.SetConfigType("dotenv")
	_ = v.ReadInConfig() // silent — missing .env is fine in production

	// Env vars override file values. Replace . with _ so nested keys work.
	v.SetEnvKeyReplacer(strings.NewReplacer(".", "_"))
	v.AutomaticEnv()

	v.SetDefault("PORT", 8080)
	v.SetDefault("RECORDINGS_DIR", "./recordings")
	v.SetDefault("MEDIAMTX_API", "http://127.0.0.1:9997")
	v.SetDefault("MEDIAMTX_HLS", "http://127.0.0.1:8888")
	v.SetDefault("MEDIAMTX_WEBRTC", "http://127.0.0.1:8889")
	v.SetDefault("MEDIAMTX_RTSP", "rtsp://127.0.0.1:8554")
	v.SetDefault("S3_REGION", "us-east-1")
	// Keys with no default must still be registered, or Unmarshal never asks
	// AutomaticEnv for them and values set only in the environment are lost.
	for _, k := range []string{"S3_ENDPOINT", "S3_BUCKET", "S3_ACCESS_KEY", "S3_SECRET_KEY", "PREVIEW_VAAPI_DEVICE"} {
		v.SetDefault(k, "")
	}

	var env Env
	if err := v.Unmarshal(&env); err != nil {
		return nil, fmt.Errorf("unmarshal env config: %w", err)
	}

	if err := env.validate(); err != nil {
		return nil, err
	}

	if err := os.MkdirAll(env.RecordingsDir, 0o755); err != nil {
		return nil, fmt.Errorf("create recordings dir %q: %w", env.RecordingsDir, err)
	}

	return &env, nil
}

func (e *Env) validate() error {
	if e.PSQLURL == "" {
		return fmt.Errorf("PSQL_URL is required")
	}
	if e.MasterKey == "" {
		return fmt.Errorf("MASTER_KEY is required")
	}
	if len(e.MasterKey) < 32 {
		return fmt.Errorf("MASTER_KEY must be at least 32 bytes")
	}
	if e.S3Enabled() && (e.S3AccessKey == "" || e.S3SecretKey == "") {
		return fmt.Errorf("S3_ACCESS_KEY and S3_SECRET_KEY are required when S3_BUCKET is set")
	}
	return nil
}
