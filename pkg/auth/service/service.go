// Package service 是 AIM 统一认证的核心业务层：
// Logto 令牌交换、AIM 会话与 Token 生命周期、设备管理、二维码登录状态机。
//
// 分层约定：
//   - 只依赖 Store / RevocationStore / TokenRegistry / Kicker 四个接口，方便单测与替换；
//   - 所有安全判断都在这一层完成，HTTP 层只做参数解析与错误映射；
//   - 不做任何「客户端说自己是移动端就信」的推断：移动端身份来自 Logto 令牌 + 专用 Application 校验。
package service

import (
	"context"
	"errors"
	"strings"
	"sync"
	"time"

	"aim/aim-server/pkg/accountnotify"
	"aim/aim-server/pkg/auth/aimtoken"
	"aim/aim-server/pkg/auth/logto"
	"aim/aim-server/pkg/common/idgen"
	"aim/aim-server/pkg/common/storage/model"
	"github.com/aim-im/aim-tools/log"
	"github.com/aim-im/aim-tools/mcontext"
)

// 业务错误：HTTP 层据此映射状态码与提示语。
var (
	ErrUnauthorized       = errors.New("auth: unauthorized")
	ErrMobileOnly         = errors.New("auth: logto login is allowed on mobile clients only")
	ErrDeviceBound        = errors.New("auth: device is bound to another user")
	ErrDeviceRevoked      = errors.New("auth: device has been revoked")
	ErrSessionRevoked     = errors.New("auth: session has been revoked")
	ErrInvalidRefresh     = errors.New("auth: invalid or expired refresh token")
	ErrRefreshReused      = errors.New("auth: refresh token replay detected")
	ErrQRNotFound         = errors.New("auth: qr login not found or expired")
	ErrQRState            = errors.New("auth: qr login state transition rejected")
	ErrQRForbidden        = errors.New("auth: qr login is not owned by current user")
	ErrQRAlreadyClaimed   = errors.New("auth: qr login credentials already claimed")
	ErrPollSecretInvalid  = errors.New("auth: invalid poll secret")
	ErrTooManyPolls       = errors.New("auth: too many polls, slow down")
	ErrDeviceNotFound     = errors.New("auth: device not found")
	ErrInvalidDeviceInput = errors.New("auth: invalid device input")
)

// Store 是认证域的持久化契约，由 pg.AuthStore 实现。
type Store interface {
	FindUserIDByAccountID(ctx context.Context, accountID string) (string, error)
	BindAccountID(ctx context.Context, userID, accountID string) error
	CreateUserWithAccount(ctx context.Context, userID, nickname, faceURL, accountID string) error
	UpdateUserProfile(ctx context.Context, userID, nickname, faceURL string) error
	TakeUser(ctx context.Context, userID string) (nickname, faceURL string, err error)

	TakeUserSettings(ctx context.Context, userID string) (*model.UserSettings, error)
	SaveUserSettings(ctx context.Context, userID string, values map[string]any, updatedAt int64) (*model.UserSettings, error)

	UpsertDevice(ctx context.Context, id string, d *model.Device) (*model.Device, error)
	TakeDevice(ctx context.Context, deviceID string) (*model.Device, error)
	ListDevices(ctx context.Context, userID string) ([]*model.Device, error)
	RevokeDevice(ctx context.Context, userID, deviceID, reason string, now time.Time) (*model.Device, []string, error)
	TouchDevice(ctx context.Context, deviceID string) error

	CreateSession(ctx context.Context, v *model.AuthSession) error
	TakeSession(ctx context.Context, id string) (*model.AuthSession, error)
	MarkSessionRefreshed(ctx context.Context, id string, expiresAt time.Time) error
	RevokeSessions(ctx context.Context, sessionIDs []string, reason string, now time.Time) error
	ActiveSessionIDsByDevice(ctx context.Context, userID, deviceID string) ([]string, error)
	ActiveSessionIDsByUser(ctx context.Context, userID string) ([]string, error)

	CreateRefreshToken(ctx context.Context, v *model.RefreshToken) error
	ConsumeRefreshToken(ctx context.Context, tokenHash, rotatedTo string) (*model.RefreshToken, error)
	FindRefreshToken(ctx context.Context, tokenHash string) (*model.RefreshToken, error)

	CreateQRLogin(ctx context.Context, v *model.QRLogin) error
	TakeQRLogin(ctx context.Context, qrLoginID string) (*model.QRLogin, error)
	TakeQRLoginByTicket(ctx context.Context, ticket string) (*model.QRLogin, error)
	MarkQRScanned(ctx context.Context, qrLoginID, userID string) (*model.QRLogin, error)
	MarkQRConfirmed(ctx context.Context, qrLoginID, userID string) (*model.QRLogin, error)
	MarkQRRejected(ctx context.Context, qrLoginID, userID string) (*model.QRLogin, error)
	MarkQRCancelled(ctx context.Context, qrLoginID string) (*model.QRLogin, error)
	ClaimQRLogin(ctx context.Context, qrLoginID, sessionID string) (*model.QRLogin, error)
}

// RevocationStore 记录被撤销的会话，让尚未过期的 Access Token 立即失效。
// LogtoVerifier 抽象 Logto 令牌校验，便于替换实现与测试。
type LogtoVerifier interface {
	VerifyAccessToken(ctx context.Context, raw string) (*logto.Identity, error)
}

// RevocationStore 抽象被撤销会话的存储。
type RevocationStore interface {
	MarkRevoked(ctx context.Context, sessionIDs []string, ttl time.Duration) error
	IsRevoked(ctx context.Context, sessionID string) (bool, error)
}

// TokenRegistry 把 AIM Access Token 写入既有 Redis 白名单，保证 IM 业务（RPC/HTTP/WS）认得它。
type TokenRegistry interface {
	SetTokenFlagEx(ctx context.Context, userID string, platformID int, token string, flag int) error
}

// Kicker 负责踢掉指定用户在某个平台的 WebSocket 连接。
type Kicker interface {
	Kick(ctx context.Context, userID string, platformID int32) error
}

// DeviceNotifier 把设备登录/退出事件复用 IM 长连接（BusinessNotification）推给同账号其它端，
// 让移动端像微信一样立即出现「网页端已登录 / 已退出」提示，而不是等下一次轮询。
type DeviceNotifier interface {
	NotifyDeviceEvent(ctx context.Context, recvUserID string, event model.DeviceEvent) error
}

// AccountGuard 是账号禁用状态的统一守卫（由 pkg/auth/account.Guard 实现）。
type AccountGuard interface {
	Check(ctx context.Context, userID string) error
}

// Config 是认证服务的可调参数。
type Config struct {
	LoginQRTicketPrefix string
	QRExpire            time.Duration
	QRPollInterval      time.Duration
	AccessTTL           time.Duration
	RefreshTTL          time.Duration
	// AutoProvision 是否在首次登录时自动创建 AIM 用户。
	AutoProvision bool
	// NewUserID 生成新的 AIM user_id（可在测试中替换）。
	NewUserID func() string
}

// Service 是统一认证服务。
type Service struct {
	store        Store
	revocation   RevocationStore
	registry     TokenRegistry
	kicker       Kicker
	notifier     DeviceNotifier
	accountGuard AccountGuard
	// accountNotifier 把注册/首次登录/新设备登录/设备撤销等账号事件交给「AIM 团队」
	// 通知链路。为 nil 表示功能未启用（未配置团队账号或缺少消息服务），此时全部跳过。
	accountNotifier AccountNotifier
	logto           LogtoVerifier
	tokens          *aimtoken.Signer
	cfg             Config

	pollMu    sync.Mutex
	pollCount map[string]*pollBucket
	now       func() time.Time
}

// AccountNotifier 接收标准化账号事件；生产实现是 accountnotify.Service。
type AccountNotifier interface {
	Handle(ctx context.Context, ev accountnotify.Event) error
}

type pollBucket struct {
	count int
	reset time.Time
}

// New 构造服务。
func New(store Store, revocation RevocationStore, registry TokenRegistry, kicker Kicker,
	logtoClient LogtoVerifier, tokens *aimtoken.Signer, cfg Config) *Service {
	if cfg.LoginQRTicketPrefix == "" {
		cfg.LoginQRTicketPrefix = "aim://login"
	}
	if cfg.QRExpire <= 0 {
		cfg.QRExpire = 120 * time.Second
	}
	if cfg.QRPollInterval <= 0 {
		cfg.QRPollInterval = 2 * time.Second
	}
	if cfg.NewUserID == nil {
		cfg.NewUserID = defaultUserID
	}
	return &Service{
		store: store, revocation: revocation, registry: registry, kicker: kicker,
		logto: logtoClient, tokens: tokens, cfg: cfg,
		pollCount: make(map[string]*pollBucket),
		now:       time.Now,
	}
}

// SetClock 仅用于测试注入。
func (s *Service) SetClock(f func() time.Time) { s.now = f }

// SetAccountGuard 注入统一的账号禁用状态守卫。
// 装配后所有登录、Refresh、扫码与 Access Token 鉴权都必须经过它。
func (s *Service) SetAccountGuard(g AccountGuard) { s.accountGuard = g }

// SetAccountNotifier 注入「AIM 团队」账号事件通知器。
func (s *Service) SetAccountNotifier(n AccountNotifier) { s.accountNotifier = n }

// notifyAccountEvent 异步投递账号事件。
//
// 为什么异步：通知失败不能让登录/退出失败——用户能不能用 App 与「有没有收到提醒」
// 是两件事。失败只记日志，事件台账里会留下 failed 状态供重试扫描。
func (s *Service) notifyAccountEvent(ev accountnotify.Event) {
	if s.accountNotifier == nil {
		return
	}
	if ev.OccurredAt.IsZero() {
		ev.OccurredAt = s.now()
	}
	go func() {
		ctx, cancel := context.WithTimeout(mcontext.NewCtx("account_event_"+ev.EventID), 10*time.Second)
		defer cancel()
		if err := s.accountNotifier.Handle(ctx, ev); err != nil {
			log.ZWarn(ctx, "account event notify failed", err,
				"eventID", ev.EventID, "eventType", string(ev.Type), "userID", ev.UserID)
		}
	}()
}

// emitLoginEvents 按「注册 / 首次登录 / 新设备 / 常规登录」四态决定发哪一条通知。
//
// 语义约定（与产品口径一致）：
//   - 刚建号 → 只发欢迎通知，避免首次登录同时收到两条；
//   - 建号后第一次登录 → 只发首次登录提醒；
//   - 已有设备的情况下出现新的 DeviceID → 发新设备登录提醒；
//   - 老设备再次主动登录 → 发一条「登录成功提醒」（每次登录一个新会话一条）；
//   - Token 刷新、WebSocket 重连不经过本函数，不会产生通知。
func (s *Service) emitLoginEvents(userID, accountID, sessionID string, d *model.Device, created, firstLogin, newDevice bool) {
	if d == nil {
		return
	}
	ev := accountnotify.Event{
		UserID:     userID,
		AccountID:  accountID,
		DeviceID:   d.DeviceID,
		DeviceType: d.DeviceType,
		DeviceName: d.DeviceName,
		Platform:   d.Platform,
		Source:     accountnotify.SourceAuthLogin,
		OccurredAt: s.now(),
	}
	switch {
	case created:
		ev.EventID = accountnotify.RegisteredEventID(userID)
		ev.Type = accountnotify.EventRegistered
	case firstLogin:
		ev.EventID = accountnotify.FirstLoginEventID(userID)
		ev.Type = accountnotify.EventFirstLogin
	case newDevice:
		ev.EventID = accountnotify.NewDeviceEventID(userID, d.DeviceID)
		ev.Type = accountnotify.EventNewDeviceLogin
	default:
		ev.EventID = accountnotify.LoginEventID(userID, sessionID)
		ev.Type = accountnotify.EventLogin
	}
	s.notifyAccountEvent(ev)
}

func (s *Service) checkAccount(ctx context.Context, userID string) error {
	if s.accountGuard == nil {
		return nil
	}
	return s.accountGuard.Check(ctx, userID)
}

// --------------------------------------------------------------- 参数对象 ---

// DeviceInput 是客户端上报的设备信息。平台字段仅用于展示与 IM 平台号映射，
// 不作为「是否移动端」的安全依据（安全依据来自 Logto 令牌）。
type DeviceInput struct {
	DeviceID   string `json:"device_id"`
	DeviceType string `json:"device_type"`
	DeviceName string `json:"device_name"`
	Platform   string `json:"platform"`
	OSVersion  string `json:"os_version"`
	AppVersion string `json:"app_version"`
}

// TokenPair 是下发给客户端的 AIM 令牌。
type TokenPair struct {
	UserID           string
	DeviceID         string
	SessionID        string
	AccessToken      string
	RefreshToken     string
	AccessExpiresAt  time.Time
	RefreshExpiresAt time.Time
	Nickname         string
	FaceURL          string
}

// LoginResult 是交换/刷新接口的返回。
type LoginResult struct {
	TokenPair
	Platform string
}

func (s *Service) platformID(deviceType string) int {
	switch strings.ToLower(strings.TrimSpace(deviceType)) {
	case model.DeviceTypeAndroid:
		return androidPlatformID
	case model.DeviceTypeIOS:
		return iosPlatformID
	case model.DeviceTypeWeb:
		return webPlatformID
	case model.DeviceTypeDesktop:
		return desktopPlatformID
	default:
		return webPlatformID
	}
}

// loginGroup 把设备类型归并为互斥的登录分组：移动端（android/ios）合计只允许一个在线端，
// Web 端只允许一个，桌面端只允许一个。不同分组之间可以同时在线。
func loginGroup(deviceType string) string {
	switch strings.ToLower(strings.TrimSpace(deviceType)) {
	case model.DeviceTypeAndroid, model.DeviceTypeIOS:
		return "mobile"
	case model.DeviceTypeDesktop:
		return "desktop"
	default:
		return "web"
	}
}

// platformIDForDevice 用于踢线时定位实际连接的平台号；桌面端区分 Windows/macOS/Linux，
// 避免 macOS/Linux 桌面端因统一按 Windows 平台号踢线而无法立即断开。
func (s *Service) platformIDForDevice(d *model.Device) int {
	if d == nil {
		return webPlatformID
	}
	if strings.EqualFold(d.DeviceType, model.DeviceTypeDesktop) {
		switch strings.ToLower(strings.TrimSpace(d.Platform)) {
		case "macos", "mac", "osx", "darwin":
			return osxPlatformID
		case "linux":
			return linuxPlatformID
		default:
			return desktopPlatformID
		}
	}
	return s.platformID(d.DeviceType)
}

// 平台号与 aim-protocol/constant 对齐（此处用常量值而非包引用，避免业务层多一个依赖方向）。
const (
	iosPlatformID     = 1
	androidPlatformID = 2
	desktopPlatformID = 3
	osxPlatformID     = 4
	webPlatformID     = 5
	linuxPlatformID   = 7
)

// validateDeviceInput 校验设备上报字段：设备 ID 必须是客户端生成的稳定标识。
func validateDeviceInput(in DeviceInput) error {
	if !validDeviceID(in.DeviceID) {
		return ErrInvalidDeviceInput
	}
	d := strings.ToLower(strings.TrimSpace(in.DeviceType))
	switch d {
	case model.DeviceTypeAndroid, model.DeviceTypeIOS, model.DeviceTypeWeb, model.DeviceTypeDesktop:
		return nil
	default:
		return ErrInvalidDeviceInput
	}
}

// validDeviceID 限制长度与字符集，避免把任意内容写进全局唯一的 device_id。
func validDeviceID(id string) bool {
	if len(id) < 8 || len(id) > 128 {
		return false
	}
	for _, r := range id {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-', r == '_', r == '.':
		default:
			return false
		}
	}
	return true
}

// defaultUserID 生成新用户内部主键。
// AIM ID Standard 1.0：用户内部 ID 用 UUIDv7（32 位小写十六进制），保留 u_ 前缀以便人工识别与日志排查；
// 与账户中心 account_id 完全解耦，绝不由手机号/邮箱/昵称派生。旧实现是 9 字节随机 token，
// 降级分支还会退化成秒级时间戳（同秒并发首次登录会撞主键），这里一并消除。
func defaultUserID() string {
	return idgen.NewWithPrefix("u_")
}
func (s *Service) resolveUser(ctx context.Context, identity *logto.Identity) (userID string, nickname string, faceURL string, created bool, err error) {
	userID, err = s.store.FindUserIDByAccountID(ctx, identity.Subject)
	if err == nil {
		nickname, faceURL, nerr := s.store.TakeUser(ctx, userID)
		if nerr != nil && !errors.Is(nerr, model.ErrNotFound) {
			return "", "", "", false, nerr
		}
		return userID, nickname, faceURL, false, nil
	}
	if !errors.Is(err, model.ErrNotFound) {
		return "", "", "", false, err
	}
	if !s.cfg.AutoProvision {
		return "", "", "", false, ErrUnauthorized
	}
	newID := s.cfg.NewUserID()
	if err := s.store.CreateUserWithAccount(ctx, newID, "", "", identity.Subject); err != nil {
		// 并发首次登录可能被另一个请求抢先建好，回查一次即可。
		// 这种情况说明账号已经存在，本次调用不算「注册」。
		if uid, ferr := s.store.FindUserIDByAccountID(ctx, identity.Subject); ferr == nil {
			return uid, "", "", false, nil
		}
		return "", "", "", false, err
	}
	return newID, "", "", true, nil
}

func isNotFound(err error) bool {
	return errors.Is(err, errNotFound)
}

// errNotFound 由 pg 层的 ErrNotFound 映射而来，避免业务层直接依赖 pg 包。
var errNotFound = errors.New("not found")

// SetNotFoundSentinel 允许在装配时把存储层的「未找到」错误绑定进来。
func SetNotFoundSentinel(err error) { errNotFound = err }
