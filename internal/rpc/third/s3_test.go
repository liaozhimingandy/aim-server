package third

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"aim/aim-server/pkg/common/storage/controller"
	"aim/aim-server/pkg/common/storage/database"

	pbThird "github.com/aim-im/aim-protocol/third"
	"github.com/aim-im/aim-tools/errs"
	"github.com/aim-im/aim-tools/s3"
)

// fakeS3Database 只实现 AccessURL，其余方法通过内嵌接口占位。
type fakeS3Database struct {
	controller.S3Database
	err error
}

func (f fakeS3Database) AccessURL(context.Context, string, time.Duration, *s3.AccessURLOption) (time.Time, string, error) {
	return time.Time{}, "", f.err
}

func newThirdServerWithStorage(err error) *thirdServer {
	return &thirdServer{s3dataBase: fakeS3Database{err: err}}
}

// 元数据里没有对象时必须变成 RecordNotFound（HTTP 层据此回 404），
// 而不是被 RPC 拦截器打上服务端故障码、最后变成 500。
func TestAccessURLMapsRecordNotFound(t *testing.T) {
	srv := newThirdServerWithStorage(errs.Wrap(database.ErrRecordNotFound))

	_, err := srv.AccessURL(context.Background(), &pbThird.AccessURLReq{Name: "aim/missing.png"})
	if err == nil {
		t.Fatal("want error, got nil")
	}
	if !errs.ErrRecordNotFound.Is(err) {
		t.Fatalf("error %v should be errs.ErrRecordNotFound (code %d)", err, errs.ErrRecordNotFound.Code())
	}
}

// 其它错误（例如对象存储不可用）必须原样透传，不能被误判成 404。
func TestAccessURLKeepsOtherErrors(t *testing.T) {
	boom := errors.New("s3 unreachable")
	srv := newThirdServerWithStorage(boom)

	_, err := srv.AccessURL(context.Background(), &pbThird.AccessURLReq{Name: "aim/x.png"})
	if err == nil {
		t.Fatal("want error, got nil")
	}
	if errs.ErrRecordNotFound.Is(err) {
		t.Fatalf("generic error must not be reported as not found: %v", err)
	}
	if !strings.Contains(err.Error(), "s3 unreachable") {
		t.Fatalf("original error should be preserved, got %v", err)
	}
}
