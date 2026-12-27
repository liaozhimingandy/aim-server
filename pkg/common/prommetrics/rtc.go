package prommetrics

import "github.com/prometheus/client_golang/prometheus"

// 第五阶段 RTC 媒体生命周期指标。复用现有 API Prometheus 监听端口与私有 registry，
// 不引入新的监控基础设施。
var (
	rtcActiveCalls = prometheus.NewGaugeVec(prometheus.GaugeOpts{
		Name: "rtc_active_calls",
		Help: "Current number of active AIM RTC calls by kind (single/group)",
	}, []string{"kind"})

	rtcLiveKitRooms = prometheus.NewGauge(prometheus.GaugeOpts{
		Name: "rtc_livekit_rooms",
		Help: "Number of LiveKit rooms observed in the latest reconciliation round",
	})

	rtcActiveParticipants = prometheus.NewGaugeVec(prometheus.GaugeOpts{
		Name: "rtc_active_participants",
		Help: "Number of LiveKit participants observed in AIM-owned rooms in the latest reconciliation round",
	}, []string{"kind"})

	rtcWebhookReceived = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "rtc_webhook_received_total",
		Help: "Total LiveKit webhook requests received by event type",
	}, []string{"event_type"})

	rtcWebhookRejected = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "rtc_webhook_rejected_total",
		Help: "Total LiveKit webhook requests rejected before persistence",
	}, []string{"reason"})

	rtcWebhookDuplicate = prometheus.NewCounter(prometheus.CounterOpts{
		Name: "rtc_webhook_duplicate_total",
		Help: "Total LiveKit webhook events recognized as duplicates by event_id",
	})

	rtcWebhookFailed = prometheus.NewCounter(prometheus.CounterOpts{
		Name: "rtc_webhook_process_failed_total",
		Help: "Total LiveKit webhook events whose processing failed (will retry)",
	})

	rtcWebhookDead = prometheus.NewCounter(prometheus.CounterOpts{
		Name: "rtc_webhook_dead_total",
		Help: "Total LiveKit webhook events that exhausted retries and entered dead-letter queue",
	})

	rtcRoomCleanupSuccess = prometheus.NewCounter(prometheus.CounterOpts{
		Name: "rtc_room_cleanup_success_total",
		Help: "Total LiveKit rooms successfully cleaned up",
	})

	rtcRoomCleanupFailure = prometheus.NewCounter(prometheus.CounterOpts{
		Name: "rtc_room_cleanup_failure_total",
		Help: "Total LiveKit room cleanup attempts that failed",
	})

	rtcRoomCleanupRetry = prometheus.NewCounter(prometheus.CounterOpts{
		Name: "rtc_room_cleanup_retry_total",
		Help: "Total LiveKit room cleanup retry attempts",
	})

	rtcReconcileRuns = prometheus.NewCounter(prometheus.CounterOpts{
		Name: "rtc_reconcile_runs_total",
		Help: "Total reconciliation rounds executed by the leader instance",
	})

	rtcReconcileInconsistencies = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "rtc_reconcile_inconsistencies_total",
		Help: "Total AIM/LiveKit inconsistencies detected by reconciliation, by kind",
	}, []string{"kind"})

	rtcParticipantAbnormalDisconnect = prometheus.NewCounter(prometheus.CounterOpts{
		Name: "rtc_participant_abnormal_disconnect_total",
		Help: "Total group call participants observed disconnected by media events (participant_left/aborted/reconcile)",
	})
)

// RTCCollectors 返回第五阶段 RTC 指标采集器列表，由 ApiInit 注册进现有 API registry。
func RTCCollectors() []prometheus.Collector {
	return []prometheus.Collector{
		rtcActiveCalls,
		rtcLiveKitRooms,
		rtcActiveParticipants,
		rtcWebhookReceived,
		rtcWebhookRejected,
		rtcWebhookDuplicate,
		rtcWebhookFailed,
		rtcWebhookDead,
		rtcRoomCleanupSuccess,
		rtcRoomCleanupFailure,
		rtcRoomCleanupRetry,
		rtcReconcileRuns,
		rtcReconcileInconsistencies,
		rtcParticipantAbnormalDisconnect,
	}
}

func RTCSetActiveCalls(kind string, n int) { rtcActiveCalls.WithLabelValues(kind).Set(float64(n)) }

func RTCSetLiveKitRooms(n int) { rtcLiveKitRooms.Set(float64(n)) }

func RTCSetActiveParticipants(kind string, n int) {
	rtcActiveParticipants.WithLabelValues(kind).Set(float64(n))
}

func RTCWebhookReceivedInc(eventType string) { rtcWebhookReceived.WithLabelValues(eventType).Inc() }

func RTCWebhookRejectedInc(reason string) { rtcWebhookRejected.WithLabelValues(reason).Inc() }

func RTCWebhookDuplicateInc() { rtcWebhookDuplicate.Inc() }

func RTCWebhookFailedInc() { rtcWebhookFailed.Inc() }

func RTCWebhookDeadInc() { rtcWebhookDead.Inc() }

func RTCRoomCleanupSuccessInc() { rtcRoomCleanupSuccess.Inc() }

func RTCRoomCleanupFailureInc() { rtcRoomCleanupFailure.Inc() }

func RTCRoomCleanupRetryInc() { rtcRoomCleanupRetry.Inc() }

func RTCReconcileRunsInc() { rtcReconcileRuns.Inc() }

func RTCReconcileInconsistencyInc(kind string) {
	rtcReconcileInconsistencies.WithLabelValues(kind).Inc()
}

func RTCParticipantAbnormalDisconnectInc() { rtcParticipantAbnormalDisconnect.Inc() }
