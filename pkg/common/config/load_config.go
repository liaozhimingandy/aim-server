package config

import (
	"github.com/aim-im/aim-tools/errs"
	"github.com/mitchellh/mapstructure"
	"github.com/spf13/viper"
	"strings"
)

func LoadConfig(path string, envPrefix string, config any) error {
	v := viper.New()
	v.SetConfigFile(path)
	v.SetEnvPrefix(envPrefix)
	v.AutomaticEnv()
	v.SetEnvKeyReplacer(strings.NewReplacer(".", "_"))

	// 配置结构可自带环境变量绑定，用于覆盖 yml 中缺失或命名不规整的键。
	if binder, ok := config.(interface{ BindEnv(*viper.Viper) }); ok {
		binder.BindEnv(v)
	}

	if err := v.ReadInConfig(); err != nil {
		return errs.WrapMsg(err, "failed to read config file", "path", path, "envPrefix", envPrefix)
	}

	if err := v.Unmarshal(config, func(config *mapstructure.DecoderConfig) {
		config.TagName = "mapstructure"
	}); err != nil {
		return errs.WrapMsg(err, "failed to unmarshal config", "path", path, "envPrefix", envPrefix)
	}

	// A config section that carries secrets fails fast when its credential was
	// neither written in the file nor injected through the environment.
	if validator, ok := config.(interface{ ValidateSecurity() error }); ok {
		if err := validator.ValidateSecurity(); err != nil {
			return errs.WrapMsg(err, "insecure configuration", "path", path)
		}
	}
	return nil
}
