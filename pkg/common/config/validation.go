package config

import (
	"fmt"
	"net"
	"net/url"
	"strconv"
	"strings"
)

// 部署凭据的最低长度与占位值检查。这里不追求密码学熵评估，但会拒绝空值、
// 明显未替换的示例占位值，避免 .env.example 被原样用于生产。
const minSecretLength = 6

var placeholderSecretFragments = []string{
	"change-me", "changeme", "change_me", "your-", "replace-me", "replace_me", "example",
}

func validateRequiredValue(name, envName, value string) error {
	v := strings.TrimSpace(value)
	if v == "" {
		return fmt.Errorf("%s is empty; set %s", name, envName)
	}
	lower := strings.ToLower(v)
	for _, fragment := range placeholderSecretFragments {
		if strings.Contains(lower, fragment) {
			return fmt.Errorf("%s still uses a placeholder value; set a real value in %s", name, envName)
		}
	}
	return nil
}

func validateRequiredSecret(name, envName, value string) error {
	if err := validateRequiredValue(name, envName, value); err != nil {
		return err
	}
	if len(strings.TrimSpace(value)) < minSecretLength {
		return fmt.Errorf("%s is too short (minimum %d characters); set %s", name, minSecretLength, envName)
	}
	return nil
}

func validateHostPort(name, raw string) error {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return fmt.Errorf("%s is empty", name)
	}
	host, portStr, err := net.SplitHostPort(raw)
	if err != nil || strings.TrimSpace(host) == "" {
		return fmt.Errorf("%s must be host:port, got %q", name, raw)
	}
	port, err := strconv.Atoi(portStr)
	if err != nil || port < 1 || port > 65535 {
		return fmt.Errorf("%s has invalid port in %q", name, raw)
	}
	return nil
}

func validateHTTPURL(name, raw string, allowEmpty bool) error {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		if allowEmpty {
			return nil
		}
		return fmt.Errorf("%s is empty", name)
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return fmt.Errorf("%s must be a valid http(s) URL, got %q", name, raw)
	}
	switch strings.ToLower(u.Scheme) {
	case "http", "https":
		return nil
	default:
		return fmt.Errorf("%s must use http:// or https://, got %q", name, raw)
	}
}

func (p *Postgres) Validate() error {
	if !p.Enable {
		return nil
	}
	if strings.TrimSpace(p.Host) == "" {
		return fmt.Errorf("postgres.yml: host is empty; set POSTGRES_HOST")
	}
	if p.Port < 1 || p.Port > 65535 {
		return fmt.Errorf("postgres.yml: port must be 1-65535, got %d", p.Port)
	}
	if strings.TrimSpace(p.Database) == "" {
		return fmt.Errorf("postgres.yml: database is empty; set POSTGRES_DATABASE")
	}
	if strings.TrimSpace(p.Username) == "" {
		return fmt.Errorf("postgres.yml: username is empty; set POSTGRES_USERNAME")
	}
	switch strings.ToLower(strings.TrimSpace(p.SSLMode)) {
	case "disable", "allow", "prefer", "require", "verify-ca", "verify-full":
	default:
		return fmt.Errorf("postgres.yml: unsupported sslMode %q", p.SSLMode)
	}
	if p.MaxOpenConns < 1 || p.MaxIdleConns < 0 || p.MaxIdleConns > p.MaxOpenConns {
		return fmt.Errorf("postgres.yml: invalid connection pool maxOpenConns=%d maxIdleConns=%d", p.MaxOpenConns, p.MaxIdleConns)
	}
	if p.ConnMaxLifeTime < 1 || p.ConnMaxIdleTime < 1 {
		return fmt.Errorf("postgres.yml: connection max life/idle time must be positive")
	}
	return nil
}

func (p *Postgres) ValidateSecurity() error {
	if !p.Enable {
		return nil
	}
	return validateRequiredSecret("postgres.yml: password", "POSTGRES_PASSWORD", p.Password)
}

func (r *Redis) Validate() error {
	if len(r.Address) == 0 {
		return fmt.Errorf("redis.yml: address is empty; set REDIS_ADDRESS")
	}
	for _, addr := range r.Address {
		if err := validateHostPort("redis.yml: address", addr); err != nil {
			return err
		}
	}
	switch strings.ToLower(strings.TrimSpace(r.RedisMode)) {
	case "", "standalone", "sentinel", "cluster":
	default:
		return fmt.Errorf("redis.yml: unsupported redisMode %q", r.RedisMode)
	}
	if r.DB < 0 {
		return fmt.Errorf("redis.yml: db must be non-negative")
	}
	if r.MaxRetry < 1 || r.PoolSize < 1 {
		return fmt.Errorf("redis.yml: maxRetry and poolSize must be positive")
	}
	return nil
}

func (k *Kafka) Validate() error {
	if len(k.Address) == 0 {
		return fmt.Errorf("kafka.yml: address is empty; set KAFKA_ADDRESS")
	}
	for _, addr := range k.Address {
		if err := validateHostPort("kafka.yml: address", addr); err != nil {
			return err
		}
	}
	return nil
}

func (o *ObjectStorage) Validate() error {
	if provider := strings.TrimSpace(strings.ToLower(o.Provider)); provider != "" && provider != "s3" {
		return fmt.Errorf("object-storage.yml: unsupported provider %q", o.Provider)
	}
	if err := validateHTTPURL("object-storage.yml: endpoint", o.Endpoint, false); err != nil {
		return err
	}
	if err := validateHTTPURL("object-storage.yml: publicEndpoint", o.PublicEndpoint, true); err != nil {
		return err
	}
	if strings.TrimSpace(o.Region) == "" {
		return fmt.Errorf("object-storage.yml: region is empty; set S3_REGION")
	}
	bucket := strings.TrimSpace(o.Bucket)
	if bucket == "" || strings.ContainsAny(bucket, "./:") || bucket != strings.ToLower(bucket) {
		return fmt.Errorf("object-storage.yml: invalid bucket %q; must be lowercase and contain no '.' '/' ':'", bucket)
	}
	return nil
}

func (o *ObjectStorage) ValidateSecurity() error {
	if err := validateRequiredValue("object-storage.yml: accessKeyID", "S3_ACCESS_KEY", o.AccessKeyID); err != nil {
		return err
	}
	return validateRequiredSecret("object-storage.yml: secretAccessKey", "S3_SECRET_KEY", o.SecretAccessKey)
}

func (r *RTC) Validate() error {
	if err := r.ValidateLifecycle(); err != nil {
		return err
	}
	return r.Limits.Validate()
}

func (r *RTC) ValidateSecurity() error {
	if !r.Enable {
		return nil
	}
	if strings.TrimSpace(r.LiveKitURL) == "" {
		return fmt.Errorf("aim-rtc.yml: livekitURL is empty; set RTC_LIVEKITURL")
	}
	if strings.TrimSpace(r.LiveKitAPIKey) == "" {
		return fmt.Errorf("aim-rtc.yml: livekitAPIKey is empty; set RTC_LIVEKITAPIKEY")
	}
	if err := validateRequiredValue("aim-rtc.yml: livekitAPIKey", "RTC_LIVEKITAPIKEY", r.LiveKitAPIKey); err != nil {
		return err
	}
	if err := validateRequiredSecret("aim-rtc.yml: livekitAPISecret", "RTC_LIVEKITAPISECRET", r.LiveKitAPISecret); err != nil {
		return err
	}
	if err := ValidateLiveKitClientURL(r.LiveKitURL); err != nil {
		return err
	}
	if strings.TrimSpace(r.LiveKitAPIURL) != "" {
		if err := validateHTTPURL("aim-rtc.yml: livekitAPIURL", r.LiveKitAPIURL, true); err != nil {
			return err
		}
	}
	return nil
}

func (p *Push) Validate() error {
	switch strings.ToLower(strings.TrimSpace(p.Enable)) {
	case "", "none", "off", "false", "getui", "jpush", "fcm":
		return nil
	default:
		return fmt.Errorf("aim-push.yml: unsupported enable %q (use none/getui/jpush)", p.Enable)
	}
}

func (p *Push) ValidateSecurity() error {
	switch strings.ToLower(strings.TrimSpace(p.Enable)) {
	case "", "none", "off", "false":
		return nil
	case "getui":
		if err := validateRequiredValue("aim-push.yml: geTui.appKey", "PUSH_GETUI_APPKEY", p.GeTui.AppKey); err != nil {
			return err
		}
		return validateRequiredSecret("aim-push.yml: geTui.masterSecret", "PUSH_GETUI_MASTERSECRET", p.GeTui.MasterSecret)
	case "jpush":
		if err := validateRequiredValue("aim-push.yml: jpush.appKey", "PUSH_JPUSH_APPKEY", p.JPush.AppKey); err != nil {
			return err
		}
		return validateRequiredSecret("aim-push.yml: jpush.masterSecret", "PUSH_JPUSH_MASTERSECRET", p.JPush.MasterSecret)
	case "fcm":
		return nil
	}
	return nil
}

func (s *Share) Validate() error {
	if s.MultiLogin.Policy < 0 {
		return fmt.Errorf("share.yml: multiLogin.policy must not be negative")
	}
	if s.MultiLogin.MaxNumOneEnd < 0 {
		return fmt.Errorf("share.yml: multiLogin.maxNumOneEnd must not be negative")
	}
	if s.RPCMaxBodySize.RequestMaxBodySize < 0 || s.RPCMaxBodySize.ResponseMaxBodySize < 0 {
		return fmt.Errorf("share.yml: rpcMaxBodySize must not be negative")
	}
	return nil
}

func (s *Share) ValidateSecurity() error {
	return validateRequiredSecret("share.yml: secret", "SHARE_SECRET", s.Secret)
}

func (c *CronTask) Validate() error {
	if strings.TrimSpace(c.CronExecuteTime) == "" {
		return fmt.Errorf("aim-crontask.yml: cronExecuteTime is empty; set AIM_CRON_EXECUTE_TIME")
	}
	if c.RetainChatRecords < 0 || c.FileExpireTime < 0 || c.SdklogExpireTime < 0 {
		return fmt.Errorf("aim-crontask.yml: retention/expire values must not be negative")
	}
	return nil
}

func (l *Log) Validate() error {
	if l.RemainLogLevel < 0 || l.RemainLogLevel > 6 {
		return fmt.Errorf("log.yml: remainLogLevel must be 0-6, got %d; set LOG_LEVEL", l.RemainLogLevel)
	}
	if l.RotationTime == 0 {
		return fmt.Errorf("log.yml: rotationTime must be positive")
	}
	return nil
}

func (a *API) Validate() error {
	if len(a.Api.Ports) == 0 {
		return fmt.Errorf("aim-api.yml: api.ports is empty")
	}
	for _, port := range a.Api.Ports {
		if port < 1 || port > 65535 {
			return fmt.Errorf("aim-api.yml: invalid api port %d", port)
		}
	}
	return nil
}

func (m *MsgGateway) Validate() error {
	if len(m.LongConnSvr.Ports) == 0 {
		return fmt.Errorf("aim-msggateway.yml: longConnSvr.ports is empty")
	}
	for _, port := range append(append([]int{}, m.RPC.Ports...), m.LongConnSvr.Ports...) {
		if port < 1 || port > 65535 {
			return fmt.Errorf("aim-msggateway.yml: invalid port %d", port)
		}
	}
	return nil
}
