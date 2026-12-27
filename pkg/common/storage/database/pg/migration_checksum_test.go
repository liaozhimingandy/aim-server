package pg

import "testing"

// Windows 本地构建嵌入 CRLF、Linux CI 构建嵌入 LF，同一份脚本必须算出一致的校验和，
// 否则会被误判成「迁移脚本被修改」而拒绝启动。
func TestMigrationChecksumIgnoresLineEndings(t *testing.T) {
	lf := []byte("create table a (id int);\ninsert into a values (1);\n")
	crlf := []byte("create table a (id int);\r\ninsert into a values (1);\r\n")
	cr := []byte("create table a (id int);\rinsert into a values (1);\r")

	if migrationChecksum(lf) != migrationChecksum(crlf) {
		t.Fatalf("LF and CRLF checksums differ: %s vs %s", migrationChecksum(lf), migrationChecksum(crlf))
	}
	if migrationChecksum(lf) != migrationChecksum(cr) {
		t.Fatalf("LF and CR checksums differ: %s vs %s", migrationChecksum(lf), migrationChecksum(cr))
	}
}

func TestMigrationChecksumDetectsContentChange(t *testing.T) {
	a := []byte("create table a (id int);\n")
	b := []byte("create table a (id bigint);\n")
	if migrationChecksum(a) == migrationChecksum(b) {
		t.Fatal("content change must change the checksum")
	}
}

func TestMigrationChecksumIgnoresBOM(t *testing.T) {
	plain := []byte("create table a (id int);\n")
	withBOM := append([]byte{0xEF, 0xBB, 0xBF}, plain...)
	if migrationChecksum(plain) != migrationChecksum(withBOM) {
		t.Fatal("UTF-8 BOM must not change the checksum")
	}
}

// 历史实现直接对原始字节哈希，库里可能存着 CRLF 版本的校验和；
// 这类记录应当被识别为「换行差异」并自动刷新，而不是阻断启动。
func TestIsLegacyChecksum(t *testing.T) {
	lf := []byte("create table a (id int);\ninsert into a values (1);\n")
	crlfHash := migrationChecksum([]byte("create table a (id int);\r\ninsert into a values (1);\r\n"))

	if !isLegacyChecksum(lf, crlfHash) {
		t.Fatal("CRLF checksum should be recognized as a legacy variant")
	}
	if isLegacyChecksum(lf, "deadbeef") {
		t.Fatal("unrelated checksum must not be treated as legacy")
	}
	if isLegacyChecksum([]byte("create table b (id int);\n"), crlfHash) {
		t.Fatal("different content must not be treated as legacy")
	}
}
