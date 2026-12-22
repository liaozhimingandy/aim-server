package config

import (
	"fmt"
	"strings"
)

// ValidateSecurity is the fail-fast gate for configuration that carries
// secrets. It is called once after every config file is loaded, so a missing
// production secret stops the process instead of silently running with an
// empty or default credential.
//
// Secrets are supplied through environment variables (viper AutomaticEnv):
//   - RTC_LIVEKITAPISECRET
//   - RTC_LIVEKITAPIKEY
//   - RTC_LIVEKITURL
//   - AIMENV_OBJECT_STORAGE_SECRETACCESSKEY
func (o *ObjectStorage) ValidateSecurity() error {
	if strings.TrimSpace(o.SecretAccessKey) == "" {
		return fmt.Errorf("object-storage.yml: secretAccessKey is empty; set AIMENV_OBJECT_STORAGE_SECRETACCESSKEY")
	}
	if strings.TrimSpace(o.AccessKeyID) == "" {
		return fmt.Errorf("object-storage.yml: accessKeyID is empty; set AIMENV_OBJECT_STORAGE_ACCESSKEYID")
	}
	return nil
}

// ValidateSecurity refuses to start RTC when LiveKit is enabled without a
// signing secret or required connection settings, because every call token
// would otherwise be unsigned or clients would receive an unusable URL.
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
	if strings.TrimSpace(r.LiveKitAPISecret) == "" {
		return fmt.Errorf("aim-rtc.yml: livekitAPISecret is empty; set RTC_LIVEKITAPISECRET")
	}
	return nil
}

// ValidateSecurity rejects a push provider that is selected but has no
// credentials, instead of sending unauthenticated requests at runtime.
func (p *Push) ValidateSecurity() error {
	switch strings.ToLower(strings.TrimSpace(p.Enable)) {
	case "", "none", "off", "false":
		return nil
	case "getui", "geTui":
		if strings.TrimSpace(p.GeTui.AppKey) == "" || strings.TrimSpace(p.GeTui.MasterSecret) == "" {
			return fmt.Errorf("aim-push.yml: geTui requires appKey and masterSecret (AIMENV_AIM_PUSH_GETUI_MASTERSECRET)")
		}
	case "jpush":
		if strings.TrimSpace(p.JPush.AppKey) == "" || strings.TrimSpace(p.JPush.MasterSecret) == "" {
			return fmt.Errorf("aim-push.yml: jpush requires appKey and masterSecret (AIMENV_AIM_PUSH_JPUSH_MASTERSECRET)")
		}
	}
	return nil
}
