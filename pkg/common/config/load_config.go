package config

import (
	"reflect"
	"strings"

	"github.com/aim-im/aim-tools/errs"
	"github.com/mitchellh/mapstructure"
	"github.com/spf13/viper"
)

// LoadConfig 统一加载单个配置文件，固定优先级：
//
//	程序默认值 < config 文件 < ENV 环境变量
//
// 空字符串和纯空白环境变量按“未设置”处理，不会覆盖 config 文件。
func LoadConfig(path string, envPrefix string, config any) error {
	v := viper.New()
	v.AllowEmptyEnv(false)
	v.SetConfigFile(path)
	v.SetEnvPrefix(envPrefix)
	v.SetEnvKeyReplacer(strings.NewReplacer(".", "_"))

	// 1. 把程序默认值写入 Viper 的 default 层（最低优先级）。
	if err := registerDefaults(v, config); err != nil {
		return errs.WrapMsg(err, "failed to register config defaults", "path", path, "envPrefix", envPrefix)
	}

	v.AutomaticEnv()

	// 2. 配置结构显式声明的部署环境变量写入 override 层，高于
	// AutomaticEnv（旧 AIMENV_* 前缀）与 config 文件。
	if binder, ok := config.(interface{ BindEnv(*viper.Viper) }); ok {
		binder.BindEnv(v)
	}

	// 3. 读取 config 文件；文件不存在或 YAML 格式错误都明确返回失败。
	if err := v.ReadInConfig(); err != nil {
		return errs.WrapMsg(err, "failed to read config file", "path", path, "envPrefix", envPrefix)
	}

	// 4. 解码到全新的零值实例，避免 slice 默认值与更短的文件/ENV 列表合并产生脏数据。
	target := reflect.New(reflect.TypeOf(config).Elem())
	if err := v.Unmarshal(target.Interface(), func(dc *mapstructure.DecoderConfig) {
		dc.TagName = "mapstructure"
	}); err != nil {
		return errs.WrapMsg(err, "failed to unmarshal config", "path", path, "envPrefix", envPrefix)
	}
	reflect.ValueOf(config).Elem().Set(target.Elem())

	// 5. 结构合法性校验。
	if validator, ok := config.(interface{ Validate() error }); ok {
		if err := validator.Validate(); err != nil {
			return errs.WrapMsg(err, "invalid configuration", "path", path)
		}
	}

	// 6. 凭据/密钥校验：缺失或仍为占位值时 fail-fast。
	if validator, ok := config.(interface{ ValidateSecurity() error }); ok {
		if err := validator.ValidateSecurity(); err != nil {
			return errs.WrapMsg(err, "insecure configuration", "path", path)
		}
	}
	return nil
}

// registerDefaults 将 SetDefaults() 初始化的结构转换为 mapstructure map，
// 并逐项注册到 Viper default 层。这样 config 文件缺失的键自动回落到程序默认值，
// 已存在的键由文件覆盖，ENV 再覆盖文件。
func registerDefaults(v *viper.Viper, config any) error {
	rv := reflect.ValueOf(config)
	if rv.Kind() != reflect.Ptr || rv.IsNil() {
		return nil
	}
	targetType := rv.Type().Elem()
	tmp := reflect.New(targetType).Interface()
	applyDefaults(tmp)

	flat := map[string]any{}
	decoder, err := mapstructure.NewDecoder(&mapstructure.DecoderConfig{
		Result:           &flat,
		TagName:          "mapstructure",
		WeaklyTypedInput: true,
	})
	if err != nil {
		return err
	}
	if err := decoder.Decode(tmp); err != nil {
		return err
	}
	for key, value := range flat {
		v.SetDefault(key, value)
	}
	return nil
}
