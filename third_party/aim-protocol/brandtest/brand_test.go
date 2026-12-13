package brandtest

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// root returns the aim-protocol module root.
func root() string {
	_, file, _, _ := runtime.Caller(0)
	return filepath.Dir(filepath.Dir(file))
}

func walk(t *testing.T, suffix string, check func(path string, data []byte)) {
	t.Helper()
	dir := root()
	err := filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || !strings.HasSuffix(path, suffix) {
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		check(path, data)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestProtoNamespaceIsAIM(t *testing.T) {
	walk(t, ".proto", func(path string, data []byte) {
		text := string(data)
		for _, line := range strings.Split(text, "\n") {
			line = strings.TrimSpace(line)
			if strings.HasPrefix(line, "//") {
				continue
			}
			if strings.HasPrefix(line, "package openim.") {
				t.Errorf("%s: legacy proto package %q", path, line)
			}
			if strings.Contains(line, "openim.") && !strings.Contains(line, "openmeeting.") {
				t.Errorf("%s: legacy proto reference %q", path, line)
			}
		}
		if strings.Contains(text, "github.com/openimsdk/protocol") {
			t.Errorf("%s: legacy go_package module path", path)
		}
	})
}

func TestGeneratedCodeHasNoLegacyNamespace(t *testing.T) {
	walk(t, ".pb.go", func(path string, data []byte) {
		text := string(data)
		// rawDesc embeds the protobuf package name; it must not contain the
		// legacy namespace except for the intentionally separate openmeeting.*.
		for _, legacy := range []string{"openim.", "/openim.", "github.com/openimsdk/protocol"} {
			if strings.Contains(text, legacy) {
				t.Errorf("%s: generated code still contains %q", path, legacy)
			}
		}
	})
}

func TestGeneratedGRPCPathsUseAIM(t *testing.T) {
	walk(t, "_grpc.pb.go", func(path string, data []byte) {
		for _, line := range strings.Split(string(data), "\n") {
			line = strings.TrimSpace(line)
			if !strings.Contains(line, "FullMethodName = \"/") {
				continue
			}
			start := strings.Index(line, "\"/") + 1
			end := strings.Index(line[start:], "\"")
			if end < 0 {
				t.Errorf("%s: malformed FullMethodName %q", path, line)
				continue
			}
			method := line[start : start+end]
			if !strings.HasPrefix(method, "/aim.") && !strings.HasPrefix(method, "/openmeeting.") {
				t.Errorf("%s: unexpected gRPC path %q", path, method)
			}
		}
	})
}
