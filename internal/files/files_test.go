package files

import (
	"archive/tar"
	"bytes"
	"encoding/base64"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/jtsang4/lanesh/internal/protocol"
)

func TestExpand(t *testing.T) {
	home := t.TempDir()
	for in, want := range map[string]string{
		"~":           home,
		"~/a/b":       filepath.Join(home, "a", "b"),
		"rel/x":       filepath.Join(home, "rel", "x"),
		home + "/../": filepath.Dir(home),
	} {
		got, err := Expand(in, home)
		if err != nil || got != want {
			t.Errorf("Expand(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	if _, err := Expand(" ", home); err == nil {
		t.Error("empty path must fail")
	}
}

func TestWriteAndReadFile(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "sub", "f.txt")
	if _, err := WriteFile(p, protocol.FileWriteParams{Content: "hello"}); err == nil {
		t.Fatal("missing parent without create_dirs must fail")
	}
	if _, err := WriteFile(p, protocol.FileWriteParams{Content: "hello", CreateDirs: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := WriteFile(p, protocol.FileWriteParams{Content: "x"}); !errors.Is(err, ErrExists) {
		t.Fatalf("overwrite without flag: %v", err)
	}
	if _, err := WriteFile(p, protocol.FileWriteParams{Content: "aGk=", Encoding: protocol.EncodingBase64, Overwrite: true}); err != nil {
		t.Fatal(err)
	}
	res, err := ReadFile(p, 0, 0, "")
	if err != nil || res.Content != "hi" || res.Encoding != protocol.EncodingUTF8 {
		t.Fatalf("res = %+v err = %v", res, err)
	}
	if _, err := ReadFile(filepath.Join(dir, "missing"), 0, 0, ""); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing: %v", err)
	}
}

func TestPackUnpackDirectory(t *testing.T) {
	src := t.TempDir()
	_ = os.MkdirAll(filepath.Join(src, "a", "b"), 0o755)
	_ = os.WriteFile(filepath.Join(src, "top.txt"), []byte("top"), 0o600)
	_ = os.WriteFile(filepath.Join(src, "a", "b", "deep.bin"), []byte{0, 1, 2}, 0o600)
	_ = os.MkdirAll(filepath.Join(src, "empty"), 0o755)

	var buf bytes.Buffer
	sent, err := Pack(&buf, src)
	if err != nil {
		t.Fatal(err)
	}
	dst := filepath.Join(t.TempDir(), "copy")
	got, err := Unpack(bytes.NewReader(buf.Bytes()), dst, false)
	if err != nil {
		t.Fatal(err)
	}
	if got.SHA != sent.SHA || got.Bytes != 6 || sent.Bytes != 6 || got.Files != 2 || sent.Files != 2 {
		t.Fatalf("sent %+v got %+v", sent, got)
	}
	if b, _ := os.ReadFile(filepath.Join(dst, "a", "b", "deep.bin")); !bytes.Equal(b, []byte{0, 1, 2}) {
		t.Fatalf("deep.bin = %v", b)
	}
	if fi, err := os.Stat(filepath.Join(dst, "empty")); err != nil || !fi.IsDir() {
		t.Fatal("empty dir missing")
	}
	if _, err := Unpack(bytes.NewReader(buf.Bytes()), dst, false); !errors.Is(err, ErrExists) {
		t.Fatalf("existing dst: %v", err)
	}
	if _, err := Unpack(bytes.NewReader(buf.Bytes()), dst, true); err != nil {
		t.Fatalf("overwrite: %v", err)
	}
}

func TestPackUnpackFile(t *testing.T) {
	src := filepath.Join(t.TempDir(), "f.txt")
	_ = os.WriteFile(src, []byte("content"), 0o600)
	var buf bytes.Buffer
	if _, err := Pack(&buf, src); err != nil {
		t.Fatal(err)
	}
	dst := filepath.Join(t.TempDir(), "nested", "g.txt")
	if _, err := Unpack(&buf, dst, false); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(dst); string(b) != "content" {
		t.Fatalf("dst = %q", b)
	}
}

func TestUnpackRejectsTruncatedStream(t *testing.T) {
	src := t.TempDir()
	_ = os.WriteFile(filepath.Join(src, "a.txt"), []byte("a"), 0o600)
	// A stream that ends cleanly at an entry boundary but lacks the end marker.
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	_ = tw.WriteHeader(&tar.Header{Name: ".", Typeflag: tar.TypeDir, Mode: 0o755})
	_ = tw.WriteHeader(&tar.Header{Name: "a.txt", Typeflag: tar.TypeReg, Mode: 0o644, Size: 1})
	_, _ = tw.Write([]byte("a"))
	_ = tw.Close()

	dst := filepath.Join(t.TempDir(), "dst")
	_ = os.MkdirAll(dst, 0o755)
	_ = os.WriteFile(filepath.Join(dst, "precious.txt"), []byte("keep"), 0o600)
	if _, err := Unpack(&buf, dst, true); err == nil {
		t.Fatal("truncated stream must be rejected")
	}
	if b, err := os.ReadFile(filepath.Join(dst, "precious.txt")); err != nil || string(b) != "keep" {
		t.Fatal("existing destination must be left untouched")
	}
}

func TestUnpackRejectsTraversal(t *testing.T) {
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	_ = tw.WriteHeader(&tar.Header{Name: ".", Typeflag: tar.TypeDir, Mode: 0o755})
	_ = tw.WriteHeader(&tar.Header{Name: "../evil", Typeflag: tar.TypeReg, Mode: 0o644, Size: 1})
	_, _ = tw.Write([]byte("x"))
	_ = tw.Close()
	dst := filepath.Join(t.TempDir(), "out")
	if _, err := Unpack(&buf, dst, false); err == nil {
		t.Fatal("traversal must be rejected")
	}
	if _, err := os.Stat(dst); err == nil {
		t.Fatal("failed unpack must not create dst")
	}
}

func TestReadFileUTF8EdgeCases(t *testing.T) {
	dir := t.TempDir()

	write := func(name string, data []byte) string {
		t.Helper()
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, data, 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	mustDecode := func(s string) []byte {
		t.Helper()
		b, err := base64.StdEncoding.DecodeString(s)
		if err != nil {
			t.Fatalf("decode base64 %q: %v", s, err)
		}
		return b
	}

	// Invalid trailing byte at EOF must return base64 with all 4 bytes intact.
	eofInvalid := []byte{0x61, 0x62, 0x63, 0xff}
	res, err := ReadFile(write("eof_invalid.bin", eofInvalid), 0, 0, "")
	if err != nil || res.Encoding != protocol.EncodingBase64 || res.Truncated || !bytes.Equal(mustDecode(res.Content), eofInvalid) {
		t.Fatalf("eof invalid = %+v err=%v", res, err)
	}

	// Non-UTF8 bytes at EOF must return base64 and be rejected by line-range reads.
	fffe := []byte{0xff, 0xfe}
	fffePath := write("fffe.bin", fffe)
	res, err = ReadFile(fffePath, 0, 0, "")
	if err != nil || res.Encoding != protocol.EncodingBase64 || res.Truncated || !bytes.Equal(mustDecode(res.Content), fffe) {
		t.Fatalf("ff fe = %+v err=%v", res, err)
	}
	if _, err := ReadFileWithParams(fffePath, protocol.FileReadParams{StartLine: 1}); err == nil {
		t.Fatal("start_line read of ff fe must fail as binary")
	}

	// Limit=1 inside a multi-byte UTF-8 rune must return non-empty base64 (1 byte progress).
	cjk := []byte("汉字")
	res, err = ReadFile(write("cjk.txt", cjk), 0, 1, "")
	if err != nil || res.Encoding != protocol.EncodingBase64 || !res.Truncated || !bytes.Equal(mustDecode(res.Content), cjk[:1]) {
		t.Fatalf("cjk limit=1 = %+v err=%v", res, err)
	}

	// Mid-file cut inside a valid multi-byte rune trims only the incomplete prefix.
	mixedPath := write("mixed.txt", []byte("a汉b"))
	res, err = ReadFile(mixedPath, 0, 2, "")
	if err != nil || res.Encoding != protocol.EncodingUTF8 || !res.Truncated || res.Content != "a" {
		t.Fatalf("mixed limit=2 = %+v err=%v", res, err)
	}
	res, err = ReadFile(mixedPath, 1, 0, "")
	if err != nil || res.Encoding != protocol.EncodingUTF8 || res.Truncated || res.Content != "汉b" {
		t.Fatalf("mixed offset=1 = %+v err=%v", res, err)
	}

	// Invalid 0xff mid-file is not a valid incomplete UTF-8 prefix; must not be dropped.
	midInvalid := []byte("abc\xffdef")
	res, err = ReadFile(write("mid_invalid.bin", midInvalid), 0, 4, "")
	if err != nil || res.Encoding != protocol.EncodingBase64 || !res.Truncated || !bytes.Equal(mustDecode(res.Content), midInvalid[:4]) {
		t.Fatalf("mid invalid = %+v err=%v", res, err)
	}

	// Line-range read with tiny limit still emits one complete rune instead of 0 bytes.
	lineRes, err := ReadFileWithParams(write("cjk_line.txt", []byte("汉字\n")), protocol.FileReadParams{StartLine: 1, Limit: 1})
	if err != nil || lineRes.Content != "汉" || lineRes.EndLine != 1 || !lineRes.Truncated {
		t.Fatalf("cjk line limit=1 = %+v err=%v", lineRes, err)
	}
}

func TestIsIncompleteUTF8Prefix(t *testing.T) {
	cases := []struct {
		name string
		tail []byte
		want bool
	}{
		{"empty", nil, false},
		{"2-byte lead", []byte{0xC2}, true},
		{"overlong C0", []byte{0xC0}, false},
		{"overlong C1", []byte{0xC1}, false},
		{"continuation only", []byte{0x80}, false},
		{"invalid FF", []byte{0xFF}, false},
		{"complete 2-byte", []byte{0xC3, 0xA9}, false},
		{"E0 valid 2nd", []byte{0xE0, 0xA0}, true},
		{"E0 overlong 2nd", []byte{0xE0, 0x9F}, false},
		{"ED valid 2nd", []byte{0xED, 0x9F}, true},
		{"ED surrogate 2nd", []byte{0xED, 0xA0}, false},
		{"F0 valid 2nd", []byte{0xF0, 0x90}, true},
		{"F0 overlong 2nd", []byte{0xF0, 0x8F}, false},
		{"F4 valid 2nd", []byte{0xF4, 0x8F}, true},
		{"F4 out of range 2nd", []byte{0xF4, 0x90}, false},
		{"F1 valid 3 bytes", []byte{0xF1, 0x80, 0x80}, true},
		{"F1 bad 3rd byte", []byte{0xF1, 0x80, 0x41}, false},
	}
	for _, tc := range cases {
		if got := isIncompleteUTF8Prefix(tc.tail); got != tc.want {
			t.Errorf("%s (%x): got %v, want %v", tc.name, tc.tail, got, tc.want)
		}
	}
}
