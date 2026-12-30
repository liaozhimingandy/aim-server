package config

// applyDefaults 在读取 YAML 之前初始化程序默认值。
// 顺序固定为：程序默认值 -> config 文件 -> ENV；文件里出现的键覆盖这里的值，
// 文件里缺失的键继续使用这里的安全默认值。
func applyDefaults(config any) {
	if d, ok := config.(interface{ SetDefaults() }); ok {
		d.SetDefaults()
	}
}

func (l *Log) SetDefaults() {
	l.StorageLocation = "../../../../logs/"
	l.RotationTime = 24
	l.RemainRotationCount = 2
	l.RemainLogLevel = 6
	l.IsStdout = false
	l.IsJson = false
	l.IsSimplify = true
}

func (p *Postgres) SetDefaults() {
	p.Enable = true
	p.Host = "127.0.0.1"
	p.Port = 5432
	p.Database = "aim"
	p.Username = "aim"
	p.SSLMode = "disable"
	p.MaxOpenConns = 10
	p.MaxIdleConns = 2
	p.ConnMaxLifeTime = 30
	p.ConnMaxIdleTime = 10
	p.MigrateOnStart = true
}

func (r *Redis) SetDefaults() {
	r.Address = []string{"127.0.0.1:6379"}
	r.RedisMode = "standalone"
	r.DB = 0
	r.MaxRetry = 10
	r.PoolSize = 100
}

func (k *Kafka) SetDefaults() {
	k.CompressType = "none"
	k.Address = []string{"127.0.0.1:9092"}
	k.ToRedisTopic = "toRedis"
	k.ToPGTopic = "toPG"
	k.ToDLQTopic = "toPG.dlq"
	k.ToPushTopic = "toPush"
	k.ToOfflinePushTopic = "toOfflinePush"
	k.ToRedisGroupID = "redis"
	k.ToPGGroupID = "aim-pg"
	k.ToPushGroupID = "push"
	k.ToOfflineGroupID = "offlinePush"
}

func (o *ObjectStorage) SetDefaults() {
	o.Provider = "s3"
	o.Endpoint = "http://127.0.0.1:9000"
	o.Region = "us-east-1"
	o.Bucket = "aim"
	o.ForcePathStyle = true
	o.PublicRead = false
}

func (r *RTC) SetDefaults() {
	r.Enable = true
	r.RoomPrefix = "aim"
	r.CallTimeoutSeconds = 45
	r.TokenTTLSeconds = 600
	r.Limits = RTCLimits{
		Audio:                  RTCLimit{MaxParticipants: RTCDefaultMaxParticipants},
		Video:                  RTCLimit{MaxParticipants: RTCDefaultMaxParticipants},
		DisconnectGraceSeconds: RTCDefaultDisconnectGraceSeconds,
	}
	r.Webhook = RTCWebhook{
		Enabled:             true,
		MaxBodyBytes:        defaultWebhookMaxBodyBytes,
		TimeoutSeconds:      defaultWebhookTimeoutSeconds,
		MaxConcurrency:      defaultWebhookMaxConcurrency,
		MaxAttempts:         defaultWebhookMaxAttempts,
		RetryBackoffSeconds: 5,
	}
	r.Reconcile = RTCReconcile{
		Enabled:               true,
		IntervalSeconds:       15,
		QueryTimeoutSeconds:   defaultReconcileQueryTimeoutSec,
		MissingRounds:         defaultReconcileMissingRounds,
		CleanupMaxAttempts:    defaultCleanupMaxAttempts,
		CleanupRetrySeconds:   5,
		EvidenceGraceSeconds:  defaultReconcileEvidenceGrace,
		StaleCallSeconds:      defaultReconcileStaleCallSecs,
	}
}

func (p *Push) SetDefaults() {
	p.MaxConcurrentWorkers = 3
	p.Enable = "none"
	p.GeTui.PushUrl = "https://restapi.getui.com/v2/$appId"
	p.IOSPush.PushSound = "xxx"
	p.IOSPush.BadgeCount = true
	p.IOSPush.Production = false
	p.FullUserCache = false
}

func (s *Share) SetDefaults() {
	s.RpcRegisterName = RpcRegisterName{
		User:           "user",
		Friend:         "friend",
		Msg:            "msg",
		Push:           "push",
		MessageGateway: "messageGateway",
		Group:          "group",
		Auth:           "auth",
		Conversation:   "conversation",
		Third:          "third",
		QR:             "qr",
	}
	s.IMAdminUserID = []string{"imAdmin"}
	s.AimTeamUserID = "u_aim_team"
	s.MultiLogin = MultiLogin{Policy: 1, MaxNumOneEnd: 30}
	s.RPCMaxBodySize = MaxRequestBody{RequestMaxBodySize: 8 << 20, ResponseMaxBodySize: 8 << 20}
}

func (c *CronTask) SetDefaults() {
	c.CronExecuteTime = "0 2 * * *"
	c.RetainChatRecords = 365
	c.FileExpireTime = 15
	c.SdklogExpireTime = 28
	c.DeleteObjectType = []string{"msg-picture", "msg-file", "msg-voice", "msg-video", "msg-video-snapshot"}
	c.SdklogObjectType = []string{"sdklog"}
}

func (a *API) SetDefaults() {
	a.Api.ListenIP = "0.0.0.0"
	a.Api.Ports = []int{10002}
	a.Prometheus.Enable = true
	a.Prometheus.Ports = []int{12002}
	a.Authn.AutoProvision = true
	a.Authn.TokenPolicy.AccessTokenMinutes = 120
	a.Authn.TokenPolicy.RefreshTokenDays = 30
	a.Authn.QRLogin.ExpireSeconds = 120
	a.Authn.QRLogin.PollIntervalMillis = 2000
	a.Authn.QRLogin.TicketPrefix = "aim://login"
}

func (m *MsgGateway) SetDefaults() {
	m.ListenIP = "0.0.0.0"
	m.LongConnSvr.Ports = []int{10001}
	m.LongConnSvr.WebsocketMaxConnNum = 100000
	m.LongConnSvr.WebsocketMaxMsgLen = 4096
	m.LongConnSvr.WebsocketTimeout = 10
	m.RPC.Ports = []int{10140}
	m.Prometheus.Enable = true
	m.Prometheus.Ports = []int{12140}
}

func (m *MsgTransfer) SetDefaults() {
	m.Prometheus.Enable = true
	m.Prometheus.Ports = []int{12020}
}

func (a *Auth) SetDefaults() {
	a.RPC.ListenIP = "0.0.0.0"
	a.RPC.Ports = []int{10200}
	a.Prometheus.Enable = true
	a.Prometheus.Ports = []int{12200}
	a.TokenPolicy.Expire = 90
}

func (c *Conversation) SetDefaults() {
	c.RPC.ListenIP = "0.0.0.0"
	c.RPC.Ports = []int{10220}
	c.Prometheus.Enable = true
	c.Prometheus.Ports = []int{12220}
}

func (f *Friend) SetDefaults() {
	f.RPC.ListenIP = "0.0.0.0"
	f.RPC.Ports = []int{10240}
	f.Prometheus.Enable = true
	f.Prometheus.Ports = []int{12240}
}

func (g *Group) SetDefaults() {
	g.RPC.ListenIP = "0.0.0.0"
	g.RPC.Ports = []int{10260}
	g.Prometheus.Enable = true
	g.Prometheus.Ports = []int{12260}
	g.EnableHistoryForNewMembers = true
}

func (m *Msg) SetDefaults() {
	m.RPC.ListenIP = "0.0.0.0"
	m.RPC.Ports = []int{10280}
	m.Prometheus.Enable = true
	m.Prometheus.Ports = []int{12280}
}

func (q *QR) SetDefaults() {
	q.RPC.ListenIP = "0.0.0.0"
	q.RPC.Ports = []int{10340}
	q.Prometheus.Enable = true
	q.Prometheus.Ports = []int{12340}
}

func (t *Third) SetDefaults() {
	t.RPC.ListenIP = "0.0.0.0"
	t.RPC.Ports = []int{10300}
	t.Prometheus.Enable = true
	t.Prometheus.Ports = []int{12300}
	t.Object.Provider = "s3"
	t.Object.Enable = "s3"
}

func (u *User) SetDefaults() {
	u.RPC.ListenIP = "0.0.0.0"
	u.RPC.Ports = []int{10320}
	u.Prometheus.Enable = true
	u.Prometheus.Ports = []int{12320}
}

func (d *Discovery) SetDefaults() {
	d.Enable = "static"
	d.Etcd.RootDirectory = "aim"
	d.Static.Services = map[string][]string{
		"auth":           {"127.0.0.1:10200"},
		"user":           {"127.0.0.1:10320"},
		"friend":         {"127.0.0.1:10240"},
		"group":          {"127.0.0.1:10260"},
		"conversation":   {"127.0.0.1:10220"},
		"msg":            {"127.0.0.1:10280"},
		"third":          {"127.0.0.1:10300"},
		"qr":             {"127.0.0.1:10340"},
		"push":           {"127.0.0.1:10170"},
		"messageGateway": {"127.0.0.1:10140"},
	}
}

func (l *LocalCache) SetDefaults() {
	defaults := CacheConfig{Topic: "", SlotNum: 100, SlotSize: 2000, SuccessExpire: 300, FailedExpire: 5}
	l.User = defaults
	l.Group = defaults
	l.Friend = defaults
	l.Conversation = defaults
	l.User.Topic = "DELETE_CACHE_USER"
	l.Group.Topic = "DELETE_CACHE_GROUP"
	l.Friend.Topic = "DELETE_CACHE_FRIEND"
	l.Conversation.Topic = "DELETE_CACHE_CONVERSATION"
}
