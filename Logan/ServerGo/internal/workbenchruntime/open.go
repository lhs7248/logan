package workbenchruntime

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"logan/servergo/internal/config"
	"logan/servergo/internal/storage"
	"net/url"
	"os"
	"time"

	"gorm.io/driver/mysql"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
	"logan/servergo/internal/workbench"
	"logan/servergo/internal/workbench/connectors"
)

func Open(addr string) (*workbench.Server, error) {
	authPath := os.Getenv("WORKBENCH_AUTH_FILE")
	if authPath == "" {
		return nil, errors.New("WORKBENCH_AUTH_FILE is required")
	}
	auth, err := os.ReadFile(authPath)
	if err != nil {
		return nil, errors.New("cannot read workbench auth configuration")
	}
	var cfg workbench.Config
	if json.Unmarshal(auth, &cfg) != nil || len(cfg.Tokens) == 0 || len(cfg.Projects) == 0 {
		return nil, errors.New("invalid auth configuration: projects and tokens required")
	}
	if err := validateAuth(cfg); err != nil {
		return nil, err
	}
	if err := validateProfile(os.Getenv("WORKBENCH_PROFILE"), authPath, addr, os.Getenv("WORKBENCH_INTRANET_GATEWAY_ACK")); err != nil {
		return nil, err
	}
	if err := workbench.ValidateSDKConfig(cfg); err != nil {
		return nil, err
	}
	cfg.Dir = os.Getenv("WORKBENCH_DATA_DIR")
	if cfg.Dir == "" {
		cfg.Dir = "workbench-data"
	}
	if err := validateDataDir(os.Getenv("WORKBENCH_PROFILE"), cfg.Dir); err != nil {
		return nil, err
	}
	repos := map[string]string{}
	if value := os.Getenv("WORKBENCH_SOURCE_REPOS"); value != "" {
		if json.Unmarshal([]byte(value), &repos) != nil {
			return nil, errors.New("WORKBENCH_SOURCE_REPOS must be a JSON repository ID to local canonical directory map")
		}
	}
	pushProjects := []string{}
	for _, project := range cfg.Projects {
		pushProjects = append(pushProjects, project.ID)
	}
	cfg.Push, err = connectors.LoadPushConfig(os.Getenv("WORKBENCH_PUSH_CONFIG_FILE"), pushProjects)
	if err != nil {
		return nil, errors.New("invalid internal push configuration")
	}
	cfg.Source, err = connectors.NewSource(connectors.SourceConfig{Repositories: repos})
	if err != nil {
		return nil, errors.New("invalid source connector configuration")
	}
	cfg.Model, err = connectors.NewModel(connectors.ModelConfig{Endpoint: os.Getenv("WORKBENCH_MODEL_ENDPOINT"), APIKey: os.Getenv("WORKBENCH_MODEL_API_KEY"), Model: os.Getenv("WORKBENCH_MODEL")})
	if err != nil {
		return nil, errors.New("invalid model connector configuration")
	}
	protocolConfig := connectors.ProtocolConfig{EnableWeb: os.Getenv("WORKBENCH_WEB_PROTOCOL_ENABLED") == "true"}
	if value := os.Getenv("WORKBENCH_NATIVE_KEY_BASE64"); value != "" {
		protocolConfig.NativeKey, err = base64.StdEncoding.DecodeString(value)
		if err != nil {
			return nil, errors.New("invalid native key encoding")
		}
	}
	if value := os.Getenv("WORKBENCH_NATIVE_IV_BASE64"); value != "" {
		protocolConfig.NativeIV, err = base64.StdEncoding.DecodeString(value)
		if err != nil {
			return nil, errors.New("invalid native IV encoding")
		}
	}
	if path := os.Getenv("WORKBENCH_WEB_PRIVATE_KEY_FILE"); path != "" {
		protocolConfig.WebPrivateKey, err = os.ReadFile(path)
		if err != nil {
			return nil, errors.New("cannot read web private key")
		}
	}
	cfg.Protocols, err = connectors.NewProtocols(protocolConfig)
	if err != nil {
		return nil, errors.New("invalid protocol configuration")
	}
	legacyConfig := connectors.LegacyConfig{}
	if path := os.Getenv("WORKBENCH_LEGACY_CONFIG_FILE"); path != "" {
		b, e := os.ReadFile(path)
		if e != nil || json.Unmarshal(b, &legacyConfig) != nil {
			return nil, errors.New("invalid legacy configuration file")
		}
	}
	cfg.Legacy, err = connectors.NewLegacy(legacyConfig)
	if err != nil {
		return nil, errors.New("invalid legacy connector configuration")
	}
	if err := configureBlobs(&cfg, os.Getenv); err != nil {
		return nil, err
	}
	if dsn := os.Getenv("WORKBENCH_MYSQL_DSN"); dsn != "" {
		db, e := gorm.Open(mysql.Open(dsn), &gorm.Config{Logger: logger.Discard})
		if e != nil {
			return nil, errors.New("cannot connect optional workbench database")
		}
		namespace := os.Getenv("WORKBENCH_NAMESPACE")
		if namespace == "" {
			namespace = "default"
		}
		cfg.Store, e = workbench.NewMySQLStore(db, namespace)
		if e != nil {
			return nil, errors.New("cannot acquire optional workbench database lease")
		}
	}
	s, err := workbench.Open(cfg)
	if err != nil {
		return nil, err
	}
	return s, nil
}

func configureBlobs(cfg *workbench.Config, get func(string) string) error {
	switch get("WORKBENCH_RAW_STORAGE") {
	case "", "local":
		return nil
	case "oss":
	default:
		return errors.New("unknown WORKBENCH_RAW_STORAGE")
	}
	c := config.OSS{
		Endpoint: get("WORKBENCH_OSS_ENDPOINT"), Region: get("WORKBENCH_OSS_REGION"), Bucket: get("WORKBENCH_OSS_BUCKET"),
		AccessKeyID: get("WORKBENCH_OSS_ACCESS_KEY_ID"), AccessKeySecret: get("WORKBENCH_OSS_ACCESS_KEY_SECRET"),
		SessionToken: get("WORKBENCH_OSS_SESSION_TOKEN"), Prefix: "workbench/raw/", Timeout: 30 * time.Second,
	}
	u, err := url.Parse(c.Endpoint)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return errors.New("workbench OSS requires HTTPS endpoint")
	}
	store, err := storage.NewOSS(c)
	if err != nil {
		return err
	}
	cfg.Blobs = store
	cfg.BlobID = fmt.Sprintf("oss-%x", sha256.Sum256([]byte(c.Region+"\x00"+c.Bucket+"\x00"+c.Prefix)))
	return nil
}
