package config

// 配置加载测试：断言统一通过环境变量覆盖，避免与 yml 里不断调整的默认值耦合，
// 同时验证 env 前缀与键名（点号转下划线、大写）的映射规则。

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestLoadLogConfig(t *testing.T) {
	t.Setenv("AAIMENV_LOG_STORAGELOCATION", "../../../../logs/")
	var log Log
	err := LoadConfig("../../../config/log.yml", "AAIMENV_LOG", &log)
	assert.Nil(t, err)
	assert.Equal(t, "../../../../logs/", log.StorageLocation)
}

func TestLoadMinioConfig(t *testing.T) {
	t.Setenv("AAIMENV_MINIO_BUCKET", "aim-test-bucket")
	var storageConfig Minio
	err := LoadConfig("../../../config/minio.yml", "AAIMENV_MINIO", &storageConfig)
	assert.Nil(t, err)
	assert.Equal(t, "aim-test-bucket", storageConfig.Bucket)
}

func TestLoadWebhooksConfig(t *testing.T) {
	t.Setenv("AAIMENV_WEBHOOKS_BEFOREADDBLACK_TIMEOUT", "5")
	var webhooks Webhooks
	err := LoadConfig("../../../config/webhooks.yml", "AAIMENV_WEBHOOKS", &webhooks)
	assert.Nil(t, err)
	assert.Equal(t, 5, webhooks.BeforeAddBlack.Timeout)
}

func TestLoadAIMRpcUserConfig(t *testing.T) {
	t.Setenv("AAIMENV_AIM_RPC_USER_RPC_LISTENIP", "0.0.0.0")
	t.Setenv("AAIMENV_AIM_RPC_USER_RPC_PORTS", "10110,10111,10112")
	var user User
	err := LoadConfig("../../../config/aim-rpc-user.yml", "AAIMENV_AIM_RPC_USER", &user)
	assert.Nil(t, err)
	assert.Equal(t, "0.0.0.0", user.RPC.ListenIP)
	assert.Equal(t, []int{10110, 10111, 10112}, user.RPC.Ports)
}

func TestLoadNotificationConfig(t *testing.T) {
	t.Setenv("AAIMENV_NOTIFICATION_FRIENDREMARKSET_OFFLINEPUSH_TITLE", "Your friend's profile has been changed")
	var noti Notification
	err := LoadConfig("../../../config/notification.yml", "AAIMENV_NOTIFICATION", &noti)
	assert.Nil(t, err)
	assert.Equal(t, "Your friend's profile has been changed", noti.FriendRemarkSet.OfflinePush.Title)
}

func TestLoadAIMThirdConfig(t *testing.T) {
	t.Setenv("AAIMENV_AIM_RPC_THIRD_OBJECT_ENABLE", "enabled")
	t.Setenv("AAIMENV_AIM_RPC_THIRD_OBJECT_OSS_ENDPOINT", "https://oss-cn-chengdu.aliyuncs.com")
	t.Setenv("AAIMENV_AIM_RPC_THIRD_OBJECT_OSS_BUCKET", "my_bucket_name")
	t.Setenv("AAIMENV_AIM_RPC_THIRD_OBJECT_OSS_BUCKETURL", "https://my_bucket_name.oss-cn-chengdu.aliyuncs.com")
	t.Setenv("AAIMENV_AIM_RPC_THIRD_OBJECT_OSS_ACCESSKEYID", "AKID1234567890")
	t.Setenv("AAIMENV_AIM_RPC_THIRD_OBJECT_OSS_ACCESSKEYSECRET", "abc123xyz789")
	t.Setenv("AAIMENV_AIM_RPC_THIRD_OBJECT_OSS_SESSIONTOKEN", "session_token_value")
	t.Setenv("AAIMENV_AIM_RPC_THIRD_OBJECT_OSS_PUBLICREAD", "true")
	var third Third
	err := LoadConfig("../../../config/aim-rpc-third.yml", "AAIMENV_AIM_RPC_THIRD", &third)
	assert.Nil(t, err)
	assert.Equal(t, "enabled", third.Object.Enable)
	assert.Equal(t, "https://oss-cn-chengdu.aliyuncs.com", third.Object.Oss.Endpoint)
	assert.Equal(t, "my_bucket_name", third.Object.Oss.Bucket)
	assert.Equal(t, "https://my_bucket_name.oss-cn-chengdu.aliyuncs.com", third.Object.Oss.BucketURL)
	assert.Equal(t, "AKID1234567890", third.Object.Oss.AccessKeyID)
	assert.Equal(t, "abc123xyz789", third.Object.Oss.AccessKeySecret)
	assert.Equal(t, "session_token_value", third.Object.Oss.SessionToken)
	assert.Equal(t, true, third.Object.Oss.PublicRead)
}

func TestTransferConfig(t *testing.T) {
	t.Setenv("AAIMENV_AIM_MSGTRANSFER_PROMETHEUS_ENABLE", "true")
	t.Setenv("AAIMENV_AIM_MSGTRANSFER_PROMETHEUS_AUTOSETPORTS", "true")
	var tran MsgTransfer
	err := LoadConfig("../../../config/aim-msgtransfer.yml", "AAIMENV_AIM_MSGTRANSFER", &tran)
	assert.Nil(t, err)
	assert.Equal(t, true, tran.Prometheus.Enable)
	assert.Equal(t, true, tran.Prometheus.AutoSetPorts)
}
