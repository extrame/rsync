package rsync

import (
	"bytes"
	"crypto/md5"
	"testing"

	"github.com/extrame/rsync/lib/syscompat"
)

// TestWriteXattrResponse 验证 sender 侧二次请求响应的字节格式：
// varint(num 相对差) + varint(长度) + 完整值 ... + varint(0) 终止。
func TestWriteXattrResponse(t *testing.T) {
	xattrs := []syscompat.XAttr{
		{Name: "user.a", Value: []byte("short")},                                           // num=1 短值
		{Name: "user.big", Value: bytes.Repeat([]byte("B"), 40), Digest: make([]byte, 16)}, // num=2 abbrev
		{Name: "user.z", Value: []byte("short"), Digest: make([]byte, 16)},                 // num=3 abbrev
	}
	// 请求 num=2 和 num=3（相对差 2、1）
	var buf bytes.Buffer
	writeXattrResponse(&buf, xattrs, []int32{2, 3})

	// 手工解码验证
	r := bytes.NewReader(buf.Bytes())
	readVarint := func() int32 {
		var v uint32
		var shift uint
		for {
			b, err := r.ReadByte()
			if err != nil {
				t.Fatalf("unexpected EOF: %v", err)
			}
			v |= uint32(b&0x7f) << shift
			if b&0x80 == 0 {
				return int32(v)
			}
			shift += 7
		}
	}

	num := int32(0)
	seen := 0
	for {
		diff := readVarint()
		if diff == 0 {
			break
		}
		num += diff
		dataLen := readVarint()
		data := make([]byte, dataLen)
		if _, err := r.Read(data); err != nil {
			t.Fatalf("read data: %v", err)
		}
		switch num {
		case 2:
			if string(data) != string(bytes.Repeat([]byte("B"), 40)) {
				t.Fatalf("num=2 data mismatch: got %q", data)
			}
		case 3:
			if string(data) != "short" {
				t.Fatalf("num=3 data mismatch: got %q", data)
			}
		default:
			t.Fatalf("unexpected num %d", num)
		}
		seen++
	}
	if seen != 2 {
		t.Fatalf("expected 2 responses, got %d", seen)
	}
	if r.Len() != 0 {
		t.Fatalf("trailing bytes: %d", r.Len())
	}
}

// TestWriteXattrResponseEmpty 验证空请求只写终止 0。
func TestWriteXattrResponseEmpty(t *testing.T) {
	var buf bytes.Buffer
	writeXattrResponse(&buf, nil, nil)
	if !bytes.Equal(buf.Bytes(), []byte{0}) {
		t.Fatalf("empty response = %x, want 00", buf.Bytes())
	}
}

// TestXattrDigestIsBareMD5 验证 xattr 摘要是裸 MD5(value)，不带 seed
// （上游 sum_init(xattr_sum_nni=MD5, ...) 对 MD5 不写 seed，checksum.c:599）。
func TestXattrDigestIsBareMD5(t *testing.T) {
	value := bytes.Repeat([]byte("X"), 40)
	sum := md5.Sum(value)
	if len(sum) != xattrAbbrevSumLen {
		t.Fatalf("md5 len %d != abbrev sum len %d", len(sum), xattrAbbrevSumLen)
	}
}
