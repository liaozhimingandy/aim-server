package msgtransfer

import (
	"errors"
	"testing"

	"github.com/aim-im/aim-server/v3/pkg/common/config"
)

func TestResolveDLQTopic(t *testing.T) {
	cases := []struct {
		name string
		conf config.Kafka
		want string
	}{
		{name: "explicit", conf: config.Kafka{ToPGTopic: "toPG", ToDLQTopic: "custom.dlq"}, want: "custom.dlq"},
		{name: "fallback", conf: config.Kafka{ToPGTopic: "toPG"}, want: "toPG.dlq"},
		{name: "empty pg topic", conf: config.Kafka{}, want: ".dlq"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := resolveDLQTopic(&tc.conf); got != tc.want {
				t.Fatalf("resolveDLQTopic() = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestIsMsgSeqInvalid(t *testing.T) {
	if isMsgSeqInvalid(nil) {
		t.Fatal("nil error must not be treated as poison")
	}
	if !isMsgSeqInvalid(errors.New("seq is invalid: expected 5 got 7")) {
		t.Fatal("seq error should be treated as poison")
	}
	if isMsgSeqInvalid(errors.New("connection refused")) {
		t.Fatal("infrastructure error must not be treated as poison")
	}
}
