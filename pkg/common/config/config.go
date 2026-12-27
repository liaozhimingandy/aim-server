// Copyright © 2023 OpenIM. All rights reserved.
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

package config

import (
	"fmt"
	"net/url"
	"strings"
	"time"

	"aim/aim-server/pkg/common/storage/kafka"
	"github.com/aim-im/aim-tools/db/redisutil"
	"github.com/aim-im/aim-tools/s3/s3std"
)

type CacheConfig struct {
	Topic         string `mapstructure:"topic"`
	SlotNum       int    `mapstructure:"slotNum"`
	SlotSize      int    `mapstructure:"slotSize"`
	SuccessExpire int    `mapstructure:"successExpire"`
	FailedExpire  int    `mapstructure:"failedExpire"`
}

type LocalCache struct {
	User         CacheConfig `mapstructure:"user"`
	Group        CacheConfig `mapstructure:"group"`
	Friend       CacheConfig `mapstructure:"friend"`
	Conversation CacheConfig `mapstructure:"conversation"`
}

type Log struct {
	StorageLocation     string `mapstructure:"storageLocation"`
	RotationTime        uint   `mapstructure:"rotationTime"`
	RemainRotationCount uint   `mapstructure:"remainRotationCount"`
	RemainLogLevel      int    `mapstructure:"remainLogLevel"`
	IsStdout            bool   `mapstructure:"isStdout"`
	IsJson              bool   `mapstructure:"isJson"`
	IsSimplify          bool   `mapstructure:"isSimplify"`
	WithStack           bool   `mapstructure:"withStack"`
}

// ObjectStorage 是唯一对象存储配置。provider 固定为 s3，具体服务通过
// endpoint/region/bucket/凭证切换，业务代码不感知厂商。
type ObjectStorage struct {
	Provider        string `mapstructure:"provider"`
	Endpoint        string `mapstructure:"endpoint"`
	PublicEndpoint  string `mapstructure:"publicEndpoint"`
	Region          string `mapstructure:"region"`
	Bucket          string `mapstructure:"bucket"`
	AccessKeyID     string `mapstructure:"accessKeyID"`
	SecretAccessKey string `mapstructure:"secretAccessKey"`
	SessionToken    string `mapstructure:"sessionToken"`
	ForcePathStyle  bool   `mapstructure:"forcePathStyle"`
	PublicRead      bool   `mapstructure:"publicRead"`
}

// Postgres 是 AIM PostgreSQL 19 连接配置。
// 统一支持 Host/Port/Database/Username/Password/SSLMode/连接池参数，
// 凭据通过环境变量或配置文件注入，不在代码中硬编码。
type Postgres struct {
	Enable   bool   `mapstructure:"enable"`
	Host     string `mapstructure:"host"`
	Port     int    `mapstructure:"port"`
	Database string `mapstructure:"database"`
	Username string `mapstructure:"username"`
	Password string `mapstructure:"password"`
	SSLMode  string `mapstructure:"sslMode"`
	// SSLRootCert 是数据库服务端 CA 证书路径，配置后 DSN 会带上 sslrootcert，
	// 使 sslmode=verify-full 能真正校验服务端身份与域名，而不是只加密不验身。
	SSLRootCert     string `mapstructure:"sslRootCert"`
	MaxOpenConns    int    `mapstructure:"maxOpenConns"`
	MaxIdleConns    int    `mapstructure:"maxIdleConns"`
	ConnMaxLifeTime int    `mapstructure:"connMaxLifeTime"`
	ConnMaxIdleTime int    `mapstructure:"connMaxIdleTime"`
	MigrateOnStart  bool   `mapstructure:"migrateOnStart"`
}

// DSN 生成 pgx 连接串。
func (p *Postgres) DSN() string {
	host := p.Host
	if host == "" {
		host = "127.0.0.1"
	}
	port := p.Port
	if port == 0 {
		port = 5432
	}
	db := p.Database
	if db == "" {
		db = "aim"
	}
	user := p.Username
	if user == "" {
		user = "aim"
	}
	ssl := p.SSLMode
	if ssl == "" {
		ssl = "disable"
	}
	return fmt.Sprintf("postgres://%s:%s@%s:%d/%s?sslmode=%s%s",
		url.QueryEscape(user), url.QueryEscape(p.Password), host, port, db, ssl, p.sslRootCertQuery())
}

// sslRootCertQuery 在配置了 CA 证书路径时追加 sslrootcert 参数。
// 只对非 disable 的 sslmode 生效：disable 下带证书没有意义，反而容易被误认为"已启用 TLS"。
func (p *Postgres) sslRootCertQuery() string {
	cert := strings.TrimSpace(p.SSLRootCert)
	if cert == "" || strings.EqualFold(strings.TrimSpace(p.SSLMode), "disable") {
		return ""
	}
	return "&sslrootcert=" + url.QueryEscape(cert)
}

// RTC 是 AIM 通话业务配置。LiveKit 的 API Secret 只允许保存在服务端，
// 客户端只能拿到服务端签发的、绑定特定 room + identity 的短期 token。
type RTC struct {
	Enable             bool   `mapstructure:"enable"`
	LiveKitURL         string `mapstructure:"livekitURL"`         // 返回给客户端的 ws(s) 地址
	LiveKitAPIURL      string `mapstructure:"livekitAPIURL"`      // 服务端调用 RoomService 的内部 http(s) 地址，留空则由 livekitURL 推导
	LiveKitAPIKey      string `mapstructure:"livekitAPIKey"`      // LiveKit 的 api key（非密钥）
	LiveKitAPISecret   string `mapstructure:"livekitAPISecret"`   // 只用于服务端签发 token
	RoomPrefix         string `mapstructure:"roomPrefix"`         // room 名统一前缀，避免与其它系统冲突
	CallTimeoutSeconds int    `mapstructure:"callTimeoutSeconds"` // 振铃超时，超时后置为 failed
	TokenTTLSeconds    int    `mapstructure:"tokenTTLSeconds"`    // 单次 token 有效期
	// RequireFriendForCall 为 true 时只允许好友之间发起 1:1 通话。
	// 默认 false：保持与现有 IM「陌生人可发消息」策略一致，不擅自收紧业务规则。
	// 黑名单拦截始终生效，与该开关无关。
	RequireFriendForCall bool `mapstructure:"requireFriendForCall"`
	// Limits 是群组通话的服务端人数上限配置。语音与视频各自独立配置，
	// 默认 9，且任何配置都不能超过硬上限 9（见 RTCMaxParticipantsHardLimit）。
	Limits RTCLimits `mapstructure:"limits"`
	// Webhook 是 LiveKit Webhook 接收配置（第五阶段媒体生命周期）。
	Webhook RTCWebhook `mapstructure:"webhook"`
	// Reconcile 是 AIM 状态与 LiveKit 实际状态主动对账配置（第五阶段）。
	Reconcile RTCReconcile `mapstructure:"reconcile"`
}

// RTCWebhook 是 LiveKit Webhook 接收配置。
type RTCWebhook struct {
	Enabled bool `mapstructure:"enabled"`
	// MaxBodyBytes 是单个 Webhook 请求体上限（默认 1MiB，最大 8MiB）。
	MaxBodyBytes int `mapstructure:"maxBodyBytes"`
	// TimeoutSeconds 是单次 Webhook 处理超时（默认 5s）。
	TimeoutSeconds int `mapstructure:"timeoutSeconds"`
	// MaxConcurrency 是 Webhook 并发处理上限（默认 16）。
	MaxConcurrency int `mapstructure:"maxConcurrency"`
	// MaxAttempts 是事件处理失败后的最大重试次数（默认 5，超过进入死信/异常队列）。
	MaxAttempts int `mapstructure:"maxAttempts"`
	// RetryBackoffSeconds 是事件重试的基础退避秒数（默认 10，指数退避，封顶 300s）。
	RetryBackoffSeconds int `mapstructure:"retryBackoffSeconds"`
}

// RTCReconcile 是主动对账配置。
type RTCReconcile struct {
	Enabled bool `mapstructure:"enabled"`
	// IntervalSeconds 是对账周期（默认 30s，最小 5s）。
	IntervalSeconds int `mapstructure:"intervalSeconds"`
	// QueryTimeoutSeconds 是单轮对账调用 LiveKit 的超时（默认 5s）。
	QueryTimeoutSeconds int `mapstructure:"queryTimeoutSeconds"`
	// MissingRounds 是连续确认缺失/异常多少轮才自动修复（默认 2，避免单次查询失败误判）。
	MissingRounds int `mapstructure:"missingRounds"`
	// CleanupMaxAttempts 是 Room 清理重试上限（默认 8，超过置人工标记并写异常队列，仍继续低频重试）。
	CleanupMaxAttempts int `mapstructure:"cleanupMaxAttempts"`
	// CleanupRetrySeconds 是 Room 清理重试的基础退避秒数（默认 10，指数退避，封顶 300s）。
	CleanupRetrySeconds int `mapstructure:"cleanupRetrySeconds"`
	// EvidenceGraceSeconds 是"必须观测到 Room 曾存在"这条证据门槛的宽限期（默认 120s）。
	// 通话创建超过该时长后，即使从未收到 room_started Webhook（例如 Webhook 未配置/丢包），
	// 只要 LiveKit 里查不到对应 Room 也会计入缺失轮次，避免活跃通话永久卡住。
	EvidenceGraceSeconds int `mapstructure:"evidenceGraceSeconds"`
	// StaleCallSeconds 是活跃通话的绝对兜底时长（默认 3600s）。
	// 最后活动时间（创建/接听/更新时间取最大值）超过该时长仍未终结的通话一律置为失败，
	// 不依赖 LiveKit 查询结果与 Webhook 证据，保证 rtc_calls 不会永久停留 active 让双方一直被判定忙。
	StaleCallSeconds int `mapstructure:"staleCallSeconds"`
}

const (
	defaultWebhookMaxBodyBytes      = 1 << 20 // 1 MiB
	maxWebhookMaxBodyBytes          = 8 << 20 // 8 MiB
	defaultWebhookTimeoutSeconds    = 5
	defaultWebhookMaxConcurrency    = 16
	defaultWebhookMaxAttempts       = 5
	defaultWebhookRetryBackoffSecs  = 10
	defaultReconcileIntervalSeconds = 30
	defaultReconcileQueryTimeoutSec = 5
	defaultReconcileMissingRounds   = 2
	defaultCleanupMaxAttempts       = 8
	defaultCleanupRetrySeconds      = 10
	defaultReconcileEvidenceGrace   = 120
	defaultReconcileStaleCallSecs   = 3600
)

// ValidateLifecycle 校验 Webhook/对账配置：不允许负数与明显越界的值，避免带非法配置启动。
func (r RTC) ValidateLifecycle() error {
	w := r.Webhook
	for name, v := range map[string]int{
		"webhook.maxBodyBytes": w.MaxBodyBytes, "webhook.timeoutSeconds": w.TimeoutSeconds,
		"webhook.maxConcurrency": w.MaxConcurrency, "webhook.maxAttempts": w.MaxAttempts,
		"webhook.retryBackoffSeconds": w.RetryBackoffSeconds,
	} {
		if v < 0 {
			return fmt.Errorf("rtc.%s must not be negative: %d", name, v)
		}
	}
	if w.MaxBodyBytes > maxWebhookMaxBodyBytes {
		return fmt.Errorf("rtc.webhook.maxBodyBytes exceeds limit %d: %d", maxWebhookMaxBodyBytes, w.MaxBodyBytes)
	}
	if w.TimeoutSeconds > 60 {
		return fmt.Errorf("rtc.webhook.timeoutSeconds exceeds limit 60: %d", w.TimeoutSeconds)
	}
	if w.MaxConcurrency > 256 {
		return fmt.Errorf("rtc.webhook.maxConcurrency exceeds limit 256: %d", w.MaxConcurrency)
	}
	if w.MaxAttempts > 50 {
		return fmt.Errorf("rtc.webhook.maxAttempts exceeds limit 50: %d", w.MaxAttempts)
	}
	rc := r.Reconcile
	for name, v := range map[string]int{
		"reconcile.intervalSeconds": rc.IntervalSeconds, "reconcile.queryTimeoutSeconds": rc.QueryTimeoutSeconds,
		"reconcile.missingRounds": rc.MissingRounds, "reconcile.cleanupMaxAttempts": rc.CleanupMaxAttempts,
		"reconcile.cleanupRetrySeconds": rc.CleanupRetrySeconds, "reconcile.evidenceGraceSeconds": rc.EvidenceGraceSeconds,
		"reconcile.staleCallSeconds": rc.StaleCallSeconds,
	} {
		if v < 0 {
			return fmt.Errorf("rtc.%s must not be negative: %d", name, v)
		}
	}
	if rc.IntervalSeconds > 3600 {
		return fmt.Errorf("rtc.reconcile.intervalSeconds exceeds limit 3600: %d", rc.IntervalSeconds)
	}
	if rc.QueryTimeoutSeconds > 60 {
		return fmt.Errorf("rtc.reconcile.queryTimeoutSeconds exceeds limit 60: %d", rc.QueryTimeoutSeconds)
	}
	if rc.MissingRounds > 20 {
		return fmt.Errorf("rtc.reconcile.missingRounds exceeds limit 20: %d", rc.MissingRounds)
	}
	if rc.CleanupMaxAttempts > 100 {
		return fmt.Errorf("rtc.reconcile.cleanupMaxAttempts exceeds limit 100: %d", rc.CleanupMaxAttempts)
	}
	if rc.EvidenceGraceSeconds > 3600 {
		return fmt.Errorf("rtc.reconcile.evidenceGraceSeconds exceeds limit 3600: %d", rc.EvidenceGraceSeconds)
	}
	if rc.StaleCallSeconds > 86400 {
		return fmt.Errorf("rtc.reconcile.staleCallSeconds exceeds limit 86400: %d", rc.StaleCallSeconds)
	}
	return nil
}

// EffectiveMaxBodyBytes 返回生效的 Webhook 请求体上限（缺省 1MiB）。
func (w RTCWebhook) EffectiveMaxBodyBytes() int {
	if w.MaxBodyBytes <= 0 {
		return defaultWebhookMaxBodyBytes
	}
	if w.MaxBodyBytes > maxWebhookMaxBodyBytes {
		return maxWebhookMaxBodyBytes
	}
	return w.MaxBodyBytes
}

// EffectiveTimeoutSeconds 返回生效的 Webhook 单次处理超时。
func (w RTCWebhook) EffectiveTimeoutSeconds() int {
	if w.TimeoutSeconds <= 0 {
		return defaultWebhookTimeoutSeconds
	}
	return w.TimeoutSeconds
}

// EffectiveMaxConcurrency 返回生效的 Webhook 并发上限。
func (w RTCWebhook) EffectiveMaxConcurrency() int {
	if w.MaxConcurrency <= 0 {
		return defaultWebhookMaxConcurrency
	}
	return w.MaxConcurrency
}

// EffectiveMaxAttempts 返回生效的 Webhook 事件最大重试次数。
func (w RTCWebhook) EffectiveMaxAttempts() int {
	if w.MaxAttempts <= 0 {
		return defaultWebhookMaxAttempts
	}
	return w.MaxAttempts
}

// EffectiveRetryBackoffSeconds 返回生效的 Webhook 重试基础退避秒数。
func (w RTCWebhook) EffectiveRetryBackoffSeconds() int {
	if w.RetryBackoffSeconds <= 0 {
		return defaultWebhookRetryBackoffSecs
	}
	return w.RetryBackoffSeconds
}

// EffectiveIntervalSeconds 返回生效的对账周期（秒）。
func (r RTCReconcile) EffectiveIntervalSeconds() int {
	if r.IntervalSeconds <= 0 {
		return defaultReconcileIntervalSeconds
	}
	if r.IntervalSeconds < 5 {
		return 5
	}
	return r.IntervalSeconds
}

// EffectiveQueryTimeoutSeconds 返回生效的对账查询超时（秒）。
func (r RTCReconcile) EffectiveQueryTimeoutSeconds() int {
	if r.QueryTimeoutSeconds <= 0 {
		return defaultReconcileQueryTimeoutSec
	}
	return r.QueryTimeoutSeconds
}

// EffectiveMissingRounds 返回生效的连续缺失确认轮数。
func (r RTCReconcile) EffectiveMissingRounds() int {
	if r.MissingRounds <= 0 {
		return defaultReconcileMissingRounds
	}
	return r.MissingRounds
}

// EffectiveCleanupMaxAttempts 返回生效的 Room 清理重试上限。
func (r RTCReconcile) EffectiveCleanupMaxAttempts() int {
	if r.CleanupMaxAttempts <= 0 {
		return defaultCleanupMaxAttempts
	}
	return r.CleanupMaxAttempts
}

// EffectiveEvidenceGraceSeconds 返回生效的 Room 证据宽限秒数（默认 120s）。
func (r RTCReconcile) EffectiveEvidenceGraceSeconds() int {
	if r.EvidenceGraceSeconds <= 0 {
		return defaultReconcileEvidenceGrace
	}
	if r.EvidenceGraceSeconds > 3600 {
		return 3600
	}
	return r.EvidenceGraceSeconds
}

// EffectiveStaleCallSeconds 返回生效的活跃通话绝对兜底秒数（默认 3600s）。
func (r RTCReconcile) EffectiveStaleCallSeconds() int {
	if r.StaleCallSeconds <= 0 {
		return defaultReconcileStaleCallSecs
	}
	if r.StaleCallSeconds > 86400 {
		return 86400
	}
	return r.StaleCallSeconds
}

// EffectiveCleanupRetrySeconds 返回生效的 Room 清理基础退避秒数。
func (r RTCReconcile) EffectiveCleanupRetrySeconds() int {
	if r.CleanupRetrySeconds <= 0 {
		return defaultCleanupRetrySeconds
	}
	return r.CleanupRetrySeconds
}

// RTCLimit 是单个通话类型（语音/视频）的人数上限配置。
type RTCLimit struct {
	MaxParticipants int `mapstructure:"maxParticipants"`
}

// RTCLimits 是群组通话的人数上限与断线宽限配置。
type RTCLimits struct {
	Audio RTCLimit `mapstructure:"audio"`
	Video RTCLimit `mapstructure:"video"`
	// DisconnectGraceSeconds 是成员媒体连接异常断开（disconnected）后继续保留
	// 名额的宽限时间。宽限期内重连可恢复 joined，超过宽限期释放名额。
	DisconnectGraceSeconds int `mapstructure:"disconnectGraceSeconds"`
}

const (
	// RTCMaxParticipantsHardLimit 是服务端硬上限：无论配置写多少，实际生效值不会超过 9。
	RTCMaxParticipantsHardLimit = 9
	// RTCDefaultMaxParticipants 是未配置时的默认人数上限。
	RTCDefaultMaxParticipants = 9
	// RTCDefaultDisconnectGraceSeconds 是未配置时的默认断线宽限秒数。
	RTCDefaultDisconnectGraceSeconds = 30
)

// ValidateRTCLimits 校验配置合法性：不允许负值，也不允许超过硬上限 9。
// 0 表示未配置，使用默认值，合法。
func (l RTCLimits) Validate() error {
	for name, v := range map[string]int{"audio.maxParticipants": l.Audio.MaxParticipants, "video.maxParticipants": l.Video.MaxParticipants} {
		if v < 0 {
			return fmt.Errorf("rtc.limits.%s must not be negative: %d", name, v)
		}
		if v > RTCMaxParticipantsHardLimit {
			return fmt.Errorf("rtc.limits.%s exceeds hard limit %d: %d", name, RTCMaxParticipantsHardLimit, v)
		}
	}
	if l.DisconnectGraceSeconds < 0 {
		return fmt.Errorf("rtc.limits.disconnectGraceSeconds must not be negative: %d", l.DisconnectGraceSeconds)
	}
	return nil
}

// effectiveLimit 把配置值规范化为实际生效值：0 → 默认 9；超过 9 → 钳制到 9。
func effectiveLimit(v int) int {
	if v <= 0 {
		return RTCDefaultMaxParticipants
	}
	if v > RTCMaxParticipantsHardLimit {
		return RTCMaxParticipantsHardLimit
	}
	return v
}

// MaxParticipants 返回指定通话类型实际生效的人数上限（语音/视频各自配置）。
func (r RTC) MaxParticipants(callType int16) int {
	if callType == 2 { // CallTypeVideo
		return effectiveLimit(r.Limits.Video.MaxParticipants)
	}
	return effectiveLimit(r.Limits.Audio.MaxParticipants)
}

// DisconnectGraceMS 返回断线宽限期（毫秒）。
func (r RTC) DisconnectGraceMS() int64 {
	sec := r.Limits.DisconnectGraceSeconds
	if sec <= 0 {
		sec = RTCDefaultDisconnectGraceSeconds
	}
	return int64(sec) * 1000
}

type Kafka struct {
	Username           string   `mapstructure:"username"`
	Password           string   `mapstructure:"password"`
	ProducerAck        string   `mapstructure:"producerAck"`
	CompressType       string   `mapstructure:"compressType"`
	Address            []string `mapstructure:"address"`
	ToRedisTopic       string   `mapstructure:"toRedisTopic"`
	ToPGTopic          string   `mapstructure:"toPGTopic"`
	ToDLQTopic         string   `mapstructure:"toDLQTopic"`
	ToPushTopic        string   `mapstructure:"toPushTopic"`
	ToOfflinePushTopic string   `mapstructure:"toOfflinePushTopic"`
	ToRedisGroupID     string   `mapstructure:"toRedisGroupID"`
	ToPGGroupID        string   `mapstructure:"toPGGroupID"`
	ToPushGroupID      string   `mapstructure:"toPushGroupID"`
	ToOfflineGroupID   string   `mapstructure:"toOfflinePushGroupID"`

	Tls TLSConfig `mapstructure:"tls"`
}
type TLSConfig struct {
	EnableTLS          bool   `mapstructure:"enableTLS"`
	CACrt              string `mapstructure:"caCrt"`
	ClientCrt          string `mapstructure:"clientCrt"`
	ClientKey          string `mapstructure:"clientKey"`
	ClientKeyPwd       string `mapstructure:"clientKeyPwd"`
	InsecureSkipVerify bool   `mapstructure:"insecureSkipVerify"`
}

type API struct {
	// Authn 是 Logto 统一认证与二维码登录的服务端配置。
	Authn Authn `mapstructure:"authn"`
	Api   struct {
		ListenIP         string `mapstructure:"listenIP"`
		Ports            []int  `mapstructure:"ports"`
		CompressionLevel int    `mapstructure:"compressionLevel"`
	} `mapstructure:"api"`
	Prometheus struct {
		Enable       bool   `mapstructure:"enable"`
		AutoSetPorts bool   `mapstructure:"autoSetPorts"`
		Ports        []int  `mapstructure:"ports"`
		GrafanaURL   string `mapstructure:"grafanaURL"`
	} `mapstructure:"prometheus"`
}

// Authn 描述 AIM 统一认证（Logto）与扫码登录的配置。
// 只有 AIM Server 持有这些配置；客户端只知道自己那个 Logto Application 的 App ID 与回调地址。
type Authn struct {
	// AutoProvision 表示 Logto 首次登录时自动创建对应 AIM 用户。
	AutoProvision bool `mapstructure:"autoProvision"`
	Logto         struct {
		// Issuer 必须来自真实 Logto 部署（Discovery 文档里的 issuer），不猜配置。
		Issuer string `mapstructure:"issuer"`
		// ClientID 是移动端专用 Logto Application 的 App ID：
		// 配置后只有该应用签发的令牌可以换取 AIM Token，Web/Desktop 应用即使存在也无法登录。
		ClientID string `mapstructure:"clientId"`
		// Audiences 允许的 Logto API Resource indicator。
		Audiences []string `mapstructure:"audiences"`
		// RequireAudience 为 true 时访问令牌必须带 aud 且命中 Audiences。
		RequireAudience bool `mapstructure:"requireAudience"`
		// AllowOpaqueToken 允许 Logto 默认签发的不可解析访问令牌（服务端改用 userinfo 校验）。
		AllowOpaqueToken bool `mapstructure:"allowOpaqueToken"`
	} `mapstructure:"logto"`
	TokenPolicy struct {
		// AccessTokenMinutes 是 AIM Access Token 有效期。
		AccessTokenMinutes int `mapstructure:"accessTokenMinutes"`
		// RefreshTokenDays 是 AIM Refresh Token 有效期。
		RefreshTokenDays int `mapstructure:"refreshTokenDays"`
	} `mapstructure:"tokenPolicy"`
	QRLogin struct {
		// ExpireSeconds 是二维码有效期（默认 120 秒，可配置）。
		ExpireSeconds int `mapstructure:"expireSeconds"`
		// PollIntervalMillis 是建议的轮询间隔（默认 2000ms）。
		PollIntervalMillis int `mapstructure:"pollIntervalMillis"`
		// TicketPrefix 是二维码内容前缀，默认 aim://login。
		TicketPrefix string `mapstructure:"ticketPrefix"`
	} `mapstructure:"qrLogin"`
}

type CronTask struct {
	CronExecuteTime   string `mapstructure:"cronExecuteTime"`
	RetainChatRecords int    `mapstructure:"retainChatRecords"`
	// FileExpireTime 是聊天媒体对象（图片/语音/视频/视频封面/文件）的保留天数。
	FileExpireTime int `mapstructure:"fileExpireTime"`
	// DeleteObjectType 是参与 FileExpireTime 清理的对象分组。
	DeleteObjectType []string `mapstructure:"deleteObjectType"`
	// SdklogExpireTime 是 SDK 日志对象的保留天数，与聊天媒体分开配置。
	SdklogExpireTime int `mapstructure:"sdklogExpireTime"`
	// SdklogObjectType 是参与 SdklogExpireTime 清理的对象分组。
	SdklogObjectType []string `mapstructure:"sdklogObjectType"`
}

type OfflinePushConfig struct {
	Enable bool   `mapstructure:"enable"`
	Title  string `mapstructure:"title"`
	Desc   string `mapstructure:"desc"`
	Ext    string `mapstructure:"ext"`
}

type NotificationConfig struct {
	IsSendMsg        bool              `mapstructure:"isSendMsg"`
	ReliabilityLevel int               `mapstructure:"reliabilityLevel"`
	UnreadCount      bool              `mapstructure:"unreadCount"`
	OfflinePush      OfflinePushConfig `mapstructure:"offlinePush"`
}

type Notification struct {
	GroupCreated              NotificationConfig `mapstructure:"groupCreated"`
	GroupInfoSet              NotificationConfig `mapstructure:"groupInfoSet"`
	JoinGroupApplication      NotificationConfig `mapstructure:"joinGroupApplication"`
	MemberQuit                NotificationConfig `mapstructure:"memberQuit"`
	GroupApplicationAccepted  NotificationConfig `mapstructure:"groupApplicationAccepted"`
	GroupApplicationRejected  NotificationConfig `mapstructure:"groupApplicationRejected"`
	GroupOwnerTransferred     NotificationConfig `mapstructure:"groupOwnerTransferred"`
	MemberKicked              NotificationConfig `mapstructure:"memberKicked"`
	MemberInvited             NotificationConfig `mapstructure:"memberInvited"`
	MemberEnter               NotificationConfig `mapstructure:"memberEnter"`
	GroupDismissed            NotificationConfig `mapstructure:"groupDismissed"`
	GroupMuted                NotificationConfig `mapstructure:"groupMuted"`
	GroupCancelMuted          NotificationConfig `mapstructure:"groupCancelMuted"`
	GroupMemberMuted          NotificationConfig `mapstructure:"groupMemberMuted"`
	GroupMemberCancelMuted    NotificationConfig `mapstructure:"groupMemberCancelMuted"`
	GroupMemberInfoSet        NotificationConfig `mapstructure:"groupMemberInfoSet"`
	GroupMemberSetToAdmin     NotificationConfig `yaml:"groupMemberSetToAdmin"`
	GroupMemberSetToOrdinary  NotificationConfig `yaml:"groupMemberSetToOrdinaryUser"`
	GroupInfoSetAnnouncement  NotificationConfig `mapstructure:"groupInfoSetAnnouncement"`
	GroupInfoSetName          NotificationConfig `mapstructure:"groupInfoSetName"`
	FriendApplicationAdded    NotificationConfig `mapstructure:"friendApplicationAdded"`
	FriendApplicationApproved NotificationConfig `mapstructure:"friendApplicationApproved"`
	FriendApplicationRejected NotificationConfig `mapstructure:"friendApplicationRejected"`
	FriendAdded               NotificationConfig `mapstructure:"friendAdded"`
	FriendDeleted             NotificationConfig `mapstructure:"friendDeleted"`
	FriendRemarkSet           NotificationConfig `mapstructure:"friendRemarkSet"`
	BlackAdded                NotificationConfig `mapstructure:"blackAdded"`
	BlackDeleted              NotificationConfig `mapstructure:"blackDeleted"`
	FriendInfoUpdated         NotificationConfig `mapstructure:"friendInfoUpdated"`
	UserInfoUpdated           NotificationConfig `mapstructure:"userInfoUpdated"`
	UserStatusChanged         NotificationConfig `mapstructure:"userStatusChanged"`
	ConversationChanged       NotificationConfig `mapstructure:"conversationChanged"`
	ConversationSetPrivate    NotificationConfig `mapstructure:"conversationSetPrivate"`
}

type Prometheus struct {
	Enable bool  `mapstructure:"enable"`
	Ports  []int `mapstructure:"ports"`
}

type MsgGateway struct {
	RPC struct {
		RegisterIP   string `mapstructure:"registerIP"`
		AutoSetPorts bool   `mapstructure:"autoSetPorts"`
		Ports        []int  `mapstructure:"ports"`
	} `mapstructure:"rpc"`
	Prometheus  Prometheus `mapstructure:"prometheus"`
	ListenIP    string     `mapstructure:"listenIP"`
	LongConnSvr struct {
		Ports               []int `mapstructure:"ports"`
		WebsocketMaxConnNum int   `mapstructure:"websocketMaxConnNum"`
		WebsocketMaxMsgLen  int   `mapstructure:"websocketMaxMsgLen"`
		WebsocketTimeout    int   `mapstructure:"websocketTimeout"`
	} `mapstructure:"longConnSvr"`
}

type MsgTransfer struct {
	Prometheus struct {
		Enable       bool  `mapstructure:"enable"`
		AutoSetPorts bool  `mapstructure:"autoSetPorts"`
		Ports        []int `mapstructure:"ports"`
	} `mapstructure:"prometheus"`
}

type Push struct {
	RPC struct {
		RegisterIP   string `mapstructure:"registerIP"`
		ListenIP     string `mapstructure:"listenIP"`
		AutoSetPorts bool   `mapstructure:"autoSetPorts"`
		Ports        []int  `mapstructure:"ports"`
	} `mapstructure:"rpc"`
	Prometheus           Prometheus `mapstructure:"prometheus"`
	MaxConcurrentWorkers int        `mapstructure:"maxConcurrentWorkers"`
	Enable               string     `mapstructure:"enable"`
	GeTui                struct {
		PushUrl      string `mapstructure:"pushUrl"`
		MasterSecret string `mapstructure:"masterSecret"`
		AppKey       string `mapstructure:"appKey"`
		Intent       string `mapstructure:"intent"`
		ChannelID    string `mapstructure:"channelID"`
		ChannelName  string `mapstructure:"channelName"`
	} `mapstructure:"geTui"`
	FCM struct {
		FilePath string `mapstructure:"filePath"`
		AuthURL  string `mapstructure:"authURL"`
	} `mapstructure:"fcm"`
	JPush struct {
		AppKey       string `mapstructure:"appKey"`
		MasterSecret string `mapstructure:"masterSecret"`
		PushURL      string `mapstructure:"pushURL"`
		PushIntent   string `mapstructure:"pushIntent"`
	} `mapstructure:"jpush"`
	IOSPush struct {
		PushSound  string `mapstructure:"pushSound"`
		BadgeCount bool   `mapstructure:"badgeCount"`
		Production bool   `mapstructure:"production"`
	} `mapstructure:"iosPush"`
	FullUserCache bool `mapstructure:"fullUserCache"`
}

type Auth struct {
	RPC struct {
		RegisterIP   string `mapstructure:"registerIP"`
		ListenIP     string `mapstructure:"listenIP"`
		AutoSetPorts bool   `mapstructure:"autoSetPorts"`
		Ports        []int  `mapstructure:"ports"`
	} `mapstructure:"rpc"`
	Prometheus  Prometheus `mapstructure:"prometheus"`
	TokenPolicy struct {
		Expire int64 `mapstructure:"expire"`
	} `mapstructure:"tokenPolicy"`
}

type Conversation struct {
	RPC struct {
		RegisterIP   string `mapstructure:"registerIP"`
		ListenIP     string `mapstructure:"listenIP"`
		AutoSetPorts bool   `mapstructure:"autoSetPorts"`
		Ports        []int  `mapstructure:"ports"`
	} `mapstructure:"rpc"`
	Prometheus Prometheus `mapstructure:"prometheus"`
}

type Friend struct {
	RPC struct {
		RegisterIP   string `mapstructure:"registerIP"`
		ListenIP     string `mapstructure:"listenIP"`
		AutoSetPorts bool   `mapstructure:"autoSetPorts"`
		Ports        []int  `mapstructure:"ports"`
	} `mapstructure:"rpc"`
	Prometheus Prometheus `mapstructure:"prometheus"`
}

type Group struct {
	RPC struct {
		RegisterIP   string `mapstructure:"registerIP"`
		ListenIP     string `mapstructure:"listenIP"`
		AutoSetPorts bool   `mapstructure:"autoSetPorts"`
		Ports        []int  `mapstructure:"ports"`
	} `mapstructure:"rpc"`
	Prometheus                 Prometheus `mapstructure:"prometheus"`
	EnableHistoryForNewMembers bool       `mapstructure:"enableHistoryForNewMembers"`
}

type QR struct {
	RPC struct {
		RegisterIP   string `mapstructure:"registerIP"`
		ListenIP     string `mapstructure:"listenIP"`
		AutoSetPorts bool   `mapstructure:"autoSetPorts"`
		Ports        []int  `mapstructure:"ports"`
	} `mapstructure:"rpc"`
	Prometheus Prometheus `mapstructure:"prometheus"`
}

type Msg struct {
	RPC struct {
		RegisterIP   string `mapstructure:"registerIP"`
		ListenIP     string `mapstructure:"listenIP"`
		AutoSetPorts bool   `mapstructure:"autoSetPorts"`
		Ports        []int  `mapstructure:"ports"`
	} `mapstructure:"rpc"`
	Prometheus   Prometheus `mapstructure:"prometheus"`
	FriendVerify bool       `mapstructure:"friendVerify"`
}

type Third struct {
	RPC struct {
		RegisterIP   string `mapstructure:"registerIP"`
		ListenIP     string `mapstructure:"listenIP"`
		AutoSetPorts bool   `mapstructure:"autoSetPorts"`
		Ports        []int  `mapstructure:"ports"`
	} `mapstructure:"rpc"`
	Prometheus Prometheus `mapstructure:"prometheus"`
	Object     struct {
		Provider string `mapstructure:"provider"`
		Enable   string `mapstructure:"enable"`
	} `mapstructure:"object"`
}

type User struct {
	RPC struct {
		RegisterIP   string `mapstructure:"registerIP"`
		ListenIP     string `mapstructure:"listenIP"`
		AutoSetPorts bool   `mapstructure:"autoSetPorts"`
		Ports        []int  `mapstructure:"ports"`
	} `mapstructure:"rpc"`
	Prometheus Prometheus `mapstructure:"prometheus"`
}

type Redis struct {
	Address   []string `mapstructure:"address"`
	Username  string   `mapstructure:"username"`
	Password  string   `mapstructure:"password"`
	RedisMode string   `mapstructure:"redisMode"`
	DB        int      `mapstructure:"db"`
	MaxRetry  int      `mapstructure:"maxRetry"`
	PoolSize  int      `mapstructure:"poolSize"`
}

type BeforeConfig struct {
	Enable         bool     `mapstructure:"enable"`
	Timeout        int      `mapstructure:"timeout"`
	FailedContinue bool     `mapstructure:"failedContinue"`
	AllowedTypes   []string `mapstructure:"allowedTypes"`
	DeniedTypes    []string `mapstructure:"deniedTypes"`
}

type AfterConfig struct {
	Enable       bool     `mapstructure:"enable"`
	Timeout      int      `mapstructure:"timeout"`
	AttentionIds []string `mapstructure:"attentionIds"`
	AllowedTypes []string `mapstructure:"allowedTypes"`
	DeniedTypes  []string `mapstructure:"deniedTypes"`
}

type Share struct {
	Secret          string          `mapstructure:"secret"`
	RpcRegisterName RpcRegisterName `mapstructure:"rpcRegisterName"`
	IMAdminUserID   []string        `mapstructure:"imAdminUserID"`
	// AimTeamUserID 是「AIM 团队」官方系统通知账号的 user_id。
	// 它只用于「允许服务端以该身份发送正式会话消息」这一件事，不进入 IMAdminUserID，
	// 因此不会获得任何管理员接口权限。留空表示关闭账号事件通知。
	AimTeamUserID string `mapstructure:"aimTeamUserID"`
	MultiLogin    MultiLogin `mapstructure:"multiLogin"`
	RPCMaxBodySize MaxRequestBody `mapstructure:"rpcMaxBodySize"`
}

type MaxRequestBody struct {
	RequestMaxBodySize  int `mapstructure:"requestMaxBodySize"`
	ResponseMaxBodySize int `mapstructure:"responseMaxBodySize"`
}

type MultiLogin struct {
	Policy       int `mapstructure:"policy"`
	MaxNumOneEnd int `mapstructure:"maxNumOneEnd"`
}

type RpcRegisterName struct {
	User           string `mapstructure:"user"`
	Friend         string `mapstructure:"friend"`
	Msg            string `mapstructure:"msg"`
	Push           string `mapstructure:"push"`
	MessageGateway string `mapstructure:"messageGateway"`
	Group          string `mapstructure:"group"`
	Auth           string `mapstructure:"auth"`
	Conversation   string `mapstructure:"conversation"`
	Third          string `mapstructure:"third"`
	QR             string `mapstructure:"qr"`
}

func (r *RpcRegisterName) GetServiceNames() []string {
	return []string{
		r.User,
		r.Friend,
		r.Msg,
		r.Push,
		r.MessageGateway,
		r.Group,
		r.Auth,
		r.Conversation,
		r.Third,
		r.QR,
	}
}

// FullConfig stores all configurations for before and after events
type Webhooks struct {
	URL                      string       `mapstructure:"url"`
	BeforeSendSingleMsg      BeforeConfig `mapstructure:"beforeSendSingleMsg"`
	BeforeUpdateUserInfoEx   BeforeConfig `mapstructure:"beforeUpdateUserInfoEx"`
	AfterUpdateUserInfoEx    AfterConfig  `mapstructure:"afterUpdateUserInfoEx"`
	AfterSendSingleMsg       AfterConfig  `mapstructure:"afterSendSingleMsg"`
	BeforeSendGroupMsg       BeforeConfig `mapstructure:"beforeSendGroupMsg"`
	BeforeMsgModify          BeforeConfig `mapstructure:"beforeMsgModify"`
	AfterSendGroupMsg        AfterConfig  `mapstructure:"afterSendGroupMsg"`
	AfterUserOnline          AfterConfig  `mapstructure:"afterUserOnline"`
	AfterUserOffline         AfterConfig  `mapstructure:"afterUserOffline"`
	AfterUserKickOff         AfterConfig  `mapstructure:"afterUserKickOff"`
	BeforeOfflinePush        BeforeConfig `mapstructure:"beforeOfflinePush"`
	BeforeOnlinePush         BeforeConfig `mapstructure:"beforeOnlinePush"`
	BeforeGroupOnlinePush    BeforeConfig `mapstructure:"beforeGroupOnlinePush"`
	BeforeAddFriend          BeforeConfig `mapstructure:"beforeAddFriend"`
	BeforeUpdateUserInfo     BeforeConfig `mapstructure:"beforeUpdateUserInfo"`
	AfterUpdateUserInfo      AfterConfig  `mapstructure:"afterUpdateUserInfo"`
	BeforeCreateGroup        BeforeConfig `mapstructure:"beforeCreateGroup"`
	AfterCreateGroup         AfterConfig  `mapstructure:"afterCreateGroup"`
	BeforeMemberJoinGroup    BeforeConfig `mapstructure:"beforeMemberJoinGroup"`
	BeforeSetGroupMemberInfo BeforeConfig `mapstructure:"beforeSetGroupMemberInfo"`
	AfterSetGroupMemberInfo  AfterConfig  `mapstructure:"afterSetGroupMemberInfo"`
	AfterQuitGroup           AfterConfig  `mapstructure:"afterQuitGroup"`
	AfterKickGroupMember     AfterConfig  `mapstructure:"afterKickGroupMember"`
	AfterDismissGroup        AfterConfig  `mapstructure:"afterDismissGroup"`
	BeforeApplyJoinGroup     BeforeConfig `mapstructure:"beforeApplyJoinGroup"`
	AfterGroupMsgRead        AfterConfig  `mapstructure:"afterGroupMsgRead"`
	AfterSingleMsgRead       AfterConfig  `mapstructure:"afterSingleMsgRead"`
	BeforeUserRegister       BeforeConfig `mapstructure:"beforeUserRegister"`
	AfterUserRegister        AfterConfig  `mapstructure:"afterUserRegister"`
	AfterTransferGroupOwner  AfterConfig  `mapstructure:"afterTransferGroupOwner"`
	BeforeSetFriendRemark    BeforeConfig `mapstructure:"beforeSetFriendRemark"`
	AfterSetFriendRemark     AfterConfig  `mapstructure:"afterSetFriendRemark"`
	AfterGroupMsgRevoke      AfterConfig  `mapstructure:"afterGroupMsgRevoke"`
	AfterJoinGroup           AfterConfig  `mapstructure:"afterJoinGroup"`
	BeforeInviteUserToGroup  BeforeConfig `mapstructure:"beforeInviteUserToGroup"`
	AfterSetGroupInfo        AfterConfig  `mapstructure:"afterSetGroupInfo"`
	BeforeSetGroupInfo       BeforeConfig `mapstructure:"beforeSetGroupInfo"`
	AfterSetGroupInfoEx      AfterConfig  `mapstructure:"afterSetGroupInfoEx"`
	BeforeSetGroupInfoEx     BeforeConfig `mapstructure:"beforeSetGroupInfoEx"`
	AfterRevokeMsg           AfterConfig  `mapstructure:"afterRevokeMsg"`
	BeforeAddBlack           BeforeConfig `mapstructure:"beforeAddBlack"`
	AfterAddFriend           AfterConfig  `mapstructure:"afterAddFriend"`
	BeforeAddFriendAgree     BeforeConfig `mapstructure:"beforeAddFriendAgree"`
	AfterAddFriendAgree      AfterConfig  `mapstructure:"afterAddFriendAgree"`
	AfterDeleteFriend        AfterConfig  `mapstructure:"afterDeleteFriend"`
	BeforeImportFriends      BeforeConfig `mapstructure:"beforeImportFriends"`
	AfterImportFriends       AfterConfig  `mapstructure:"afterImportFriends"`
	AfterRemoveBlack         AfterConfig  `mapstructure:"afterRemoveBlack"`
}

type ZooKeeper struct {
	Schema   string   `mapstructure:"schema"`
	Address  []string `mapstructure:"address"`
	Username string   `mapstructure:"username"`
	Password string   `mapstructure:"password"`
}

type Discovery struct {
	Enable    string    `mapstructure:"enable"`
	Etcd      Etcd      `mapstructure:"etcd"`
	ZooKeeper ZooKeeper `mapstructure:"zooKeeper"`
	Static    Static    `mapstructure:"static"`
}

// Static holds the static service addresses used when discovery.enable is
// "static". Services maps a service name (as defined in
// share.rpcRegisterName) to one or more "host:port" addresses.
type Static struct {
	Services map[string][]string `mapstructure:"services"`
}

type Etcd struct {
	RootDirectory string   `mapstructure:"rootDirectory"`
	Address       []string `mapstructure:"address"`
	Username      string   `mapstructure:"username"`
	Password      string   `mapstructure:"password"`
}

func (r *Redis) Build() *redisutil.Config {
	return &redisutil.Config{
		RedisMode: r.RedisMode,
		Address:   r.Address,
		Username:  r.Username,
		Password:  r.Password,
		DB:        r.DB,
		MaxRetry:  r.MaxRetry,
		PoolSize:  r.PoolSize,
	}
}

func (k *Kafka) Build() *kafka.Config {
	return &kafka.Config{
		Username:     k.Username,
		Password:     k.Password,
		ProducerAck:  k.ProducerAck,
		CompressType: k.CompressType,
		Addr:         k.Address,
		TLS: kafka.TLSConfig{
			EnableTLS:          k.Tls.EnableTLS,
			CACrt:              k.Tls.CACrt,
			ClientCrt:          k.Tls.ClientCrt,
			ClientKey:          k.Tls.ClientKey,
			ClientKeyPwd:       k.Tls.ClientKeyPwd,
			InsecureSkipVerify: k.Tls.InsecureSkipVerify,
		},
	}
}

func (m *ObjectStorage) Build() *s3std.Config {
	formatEndpoint := func(address string) string {
		if strings.HasPrefix(address, "http://") || strings.HasPrefix(address, "https://") {
			return address
		}
		return "http://" + address
	}
	region := m.Region
	if region == "" {
		region = "us-east-1"
	}
	publicEndpoint := m.PublicEndpoint
	if publicEndpoint == "" {
		publicEndpoint = m.Endpoint
	}
	return &s3std.Config{
		Bucket:          m.Bucket,
		AccessKeyID:     m.AccessKeyID,
		SecretAccessKey: m.SecretAccessKey,
		SessionToken:    m.SessionToken,
		Region:          region,
		PublicRead:      m.PublicRead,
		ForcePathStyle:  m.ForcePathStyle,
		Endpoint:        formatEndpoint(m.Endpoint),
		SignEndpoint:    formatEndpoint(publicEndpoint),
	}
}
func (l *CacheConfig) Failed() time.Duration {
	return time.Second * time.Duration(l.FailedExpire)
}

func (l *CacheConfig) Success() time.Duration {
	return time.Second * time.Duration(l.SuccessExpire)
}

func (l *CacheConfig) Enable() bool {
	return l.Topic != "" && l.SlotNum > 0 && l.SlotSize > 0
}

var (
	DiscoveryConfigFilename       = "discovery.yml"
	KafkaConfigFileName           = "kafka.yml"
	LocalCacheConfigFileName      = "local-cache.yml"
	LogConfigFileName             = "log.yml"
	ObjectStorageConfigFileName   = "object-storage.yml"
	PostgresConfigFileName        = "postgres.yml"
	AimAPICfgFileName             = "aim-api.yml"
	AimCronTaskCfgFileName        = "aim-crontask.yml"
	AimMsgGatewayCfgFileName      = "aim-msggateway.yml"
	AimMsgTransferCfgFileName     = "aim-msgtransfer.yml"
	AimPushCfgFileName            = "aim-push.yml"
	AimRPCAuthCfgFileName         = "aim-rpc-auth.yml"
	AimRPCConversationCfgFileName = "aim-rpc-conversation.yml"
	AimRPCFriendCfgFileName       = "aim-rpc-friend.yml"
	AimRPCGroupCfgFileName        = "aim-rpc-group.yml"
	AimRPCMsgCfgFileName          = "aim-rpc-msg.yml"
	AimRPCThirdCfgFileName        = "aim-rpc-third.yml"
	AimRPCUserCfgFileName         = "aim-rpc-user.yml"
	RedisConfigFileName           = "redis.yml"
	ShareFileName                 = "share.yml"
	WebhooksConfigFileName        = "webhooks.yml"
)

func (d *Discovery) GetConfigFileName() string {
	return DiscoveryConfigFilename
}

func (k *Kafka) GetConfigFileName() string {
	return KafkaConfigFileName
}

func (lc *LocalCache) GetConfigFileName() string {
	return LocalCacheConfigFileName
}

func (l *Log) GetConfigFileName() string {
	return LogConfigFileName
}

func (m *ObjectStorage) GetConfigFileName() string {
	return ObjectStorageConfigFileName
}

func (n *Notification) GetConfigFileName() string {
	return NotificationFileName
}

func (a *API) GetConfigFileName() string {
	return AimAPICfgFileName
}

func (ct *CronTask) GetConfigFileName() string {
	return AimCronTaskCfgFileName
}

func (mg *MsgGateway) GetConfigFileName() string {
	return AimMsgGatewayCfgFileName
}

func (mt *MsgTransfer) GetConfigFileName() string {
	return AimMsgTransferCfgFileName
}

func (p *Push) GetConfigFileName() string {
	return AimPushCfgFileName
}

func (a *Auth) GetConfigFileName() string {
	return AimRPCAuthCfgFileName
}

func (c *Conversation) GetConfigFileName() string {
	return AimRPCConversationCfgFileName
}

func (f *Friend) GetConfigFileName() string {
	return AimRPCFriendCfgFileName
}

func (g *Group) GetConfigFileName() string {
	return AimRPCGroupCfgFileName
}

func (m *Msg) GetConfigFileName() string {
	return AimRPCMsgCfgFileName
}

func (t *Third) GetConfigFileName() string {
	return AimRPCThirdCfgFileName
}

func (u *User) GetConfigFileName() string {
	return AimRPCUserCfgFileName
}

func (r *Redis) GetConfigFileName() string {
	return RedisConfigFileName
}

func (s *Share) GetConfigFileName() string {
	return ShareFileName
}

func (w *Webhooks) GetConfigFileName() string {
	return WebhooksConfigFileName
}
