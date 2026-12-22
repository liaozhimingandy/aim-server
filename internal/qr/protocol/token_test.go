package protocol

import (
	"errors"
	"strings"
	"testing"

	"aim/aim-server/pkg/common/servererrs"
)

func TestGenerateTokenFormatAndHash(t *testing.T) {
	seen := make(map[string]struct{})
	for i := 0; i < 100; i++ {
		token, err := GenerateToken()
		if err != nil {
			t.Fatalf("GenerateToken: %v", err)
		}
		if len(token) != TokenLength {
			t.Fatalf("token length=%d, want %d", len(token), TokenLength)
		}
		if err := ValidateToken(token); err != nil {
			t.Fatalf("ValidateToken(%q): %v", token, err)
		}
		if _, ok := seen[token]; ok {
			t.Fatalf("duplicate token generated: %s", token)
		}
		seen[token] = struct{}{}
		hash := HashToken(token)
		if len(hash) != 64 || strings.ToLower(hash) != hash {
			t.Fatalf("unexpected hash format: %q", hash)
		}
		if got := HashToken(token); got != hash {
			t.Fatalf("hash not deterministic")
		}
		if HashToken(token) == token {
			t.Fatalf("hash equals raw token")
		}
	}
}

func TestValidateTokenRejectsInvalid(t *testing.T) {
	valid, err := GenerateToken()
	if err != nil {
		t.Fatal(err)
	}
	cases := []string{
		"",
		"short",
		valid + "x",
		valid[:len(valid)-1] + "=",
		" " + valid,
		valid[:10] + "/" + valid[11:],
		valid[:TokenLength-1],
	}
	for _, tc := range cases {
		if err := ValidateToken(tc); !errors.Is(err, servererrs.ErrInvalidInviteToken) {
			t.Fatalf("ValidateToken(%q) err=%v, want ErrInvalidInviteToken", tc, err)
		}
	}
}

func TestInviteURI(t *testing.T) {
	token, err := GenerateToken()
	if err != nil {
		t.Fatal(err)
	}
	var _ = BuildInviteURI(token)
	tests := []string{
		token,
		BuildInviteURI(token),
		BuildInviteURL("https://www.alsoapp.com", token),
		"https://www.alsoapp.com/invite/" + token + "?from=qr",
		"/invite/" + token + "#frag",
	}
	for _, raw := range tests {
		got, err := ParseInviteURI(raw)
		if err != nil {
			t.Fatalf("ParseInviteURI(%q): %v", raw, err)
		}
		if got != token {
			t.Fatalf("ParseInviteURI(%q)=%q, want %q", raw, got, token)
		}
	}

	bad := []string{
		"",
		"https://www.alsoapp.com/other/" + token,
		"/invite/" + token + "/extra",
		"/invite/",
		"https://www.alsoapp.com/invite/not-a-valid-token",
	}
	for _, raw := range bad {
		if _, err := ParseInviteURI(raw); !errors.Is(err, servererrs.ErrInvalidInviteToken) {
			t.Fatalf("ParseInviteURI(%q) err=%v, want ErrInvalidInviteToken", raw, err)
		}
	}
}
