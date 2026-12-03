package rsync

import (
	"fmt"
	"io"
	"strings"
)

// negotiated strings 握手（对应官方 compat.c:negotiate_the_strings，
// rsync >= 3.2，client_info 含 'v' 时启用）。
//
// 协议：双方各自把候选列表以 vstring 发给对端（先全部发完再读），
// 然后读取对端列表；选择规则是"取客户端列表中第一个也出现在服务端
// 列表里的名字"。显式指定 --checksum-choice / --compress-choice 时
// 双方都跳过该域的线上协商（选项经 argv 传给 server，各自本地解析）。
//
// vstring 格式（io.c:read_vstring/write_vstring）：
//	1 字节长度；>0x7F 时 2 字节（首字节置 0x80，len = (b0&0x7F)*256 + b1）

// checksumChoices / compressChoices 是 gosync 客户端的默认候选列表。
// 官方默认顺序为 xxh128 xxh3 xxh64 xxhash md5 md4 sha1（客户端省略 none）；
// gosync 通过 zeebo/xxh3 + cespare/xxhash 支持 xxhash 全系与 md5，
// 未实现的 md4/sha1 不进列表（协商取客户端列表第一个被服务端支持的，
// 收窄列表保证选中的算法一定可用）。
var checksumChoices = []string{"xxh128", "xxh3", "xxh64", "xxhash", "md5"}

// 官方默认压缩候选顺序（客户端省略 none）：zstd lz4 zlibx zlib。
// zlibx 是 zlib 的扩展变体（gosync 未实现），不进列表。
var compressChoices = []string{"zstd", "lz4", "zlib"}

func writeVString(w io.Writer, s string) error {
	if len(s) > 0x7FFF {
		return fmt.Errorf("over-long vstring (%d bytes)", len(s))
	}
	if len(s) > 0x7F {
		b0 := byte(len(s)/0x100) | 0x80
		if _, err := w.Write([]byte{b0, byte(len(s) & 0xFF)}); err != nil {
			return err
		}
	} else {
		if _, err := w.Write([]byte{byte(len(s))}); err != nil {
			return err
		}
	}
	if len(s) > 0 {
		_, err := w.Write([]byte(s))
		return err
	}
	return nil
}

func readVString(r io.Reader) (string, error) {
	var b [2]byte
	if _, err := io.ReadFull(r, b[:1]); err != nil {
		return "", fmt.Errorf("read vstring len: %w", err)
	}
	length := int(b[0])
	if length&0x80 != 0 {
		if _, err := io.ReadFull(r, b[1:2]); err != nil {
			return "", fmt.Errorf("read vstring ext len: %w", err)
		}
		length = (length&0x7F)*0x100 + int(b[1])
	}
	if length == 0 {
		return "", nil
	}
	buf := make([]byte, length)
	if _, err := io.ReadFull(r, buf); err != nil {
		return "", fmt.Errorf("read vstring body: %w", err)
	}
	return string(buf), nil
}

// pickChoice 按官方 parse_negotiate_str 语义：取客户端列表中
// 第一个也出现在服务端列表里的名字。
func pickChoice(clientList, serverList []string) (string, error) {
	server := make(map[string]bool, len(serverList))
	for _, n := range serverList {
		server[n] = true
	}
	for _, n := range clientList {
		if server[n] {
			return n, nil
		}
	}
	return "", fmt.Errorf("failed to negotiate: client list [%s] has no match in server list [%s]",
		strings.Join(clientList, " "), strings.Join(serverList, " "))
}

func parseChoiceList(s string) []string {
	return strings.Fields(s)
}

// negotiateStrings 执行线上协商（客户端视角）。
//
// checksumList / compressList 为空字符串表示该域不做线上协商
// （显式 choice，双方经 argv 各自解析），此时也不读对端的列表。
// 返回协商结果：Checksum 为空表示显式 choice 或未协商；
// Compress 同理（未启用 -z 时也为空）。
//
// 时序（compat.c:negotiate_the_strings，双方先发后读避免死锁）：
//
//	client 发 checksum 列表 → client 发 compress 列表（如启用 -z）
//	client 读 server checksum 列表 → client 读 server compress 列表（如启用）
func negotiateStrings(r io.Reader, w io.Writer, checksumList, compressList string) (checksum, compress string, err error) {
	if checksumList != "" {
		debugf("[NEG] send checksum list=%q\n", checksumList)
		if err := writeVString(w, checksumList); err != nil {
			return "", "", fmt.Errorf("send checksum list: %w", err)
		}
	}
	if compressList != "" {
		debugf("[NEG] send compress list=%q\n", compressList)
		if err := writeVString(w, compressList); err != nil {
			return "", "", fmt.Errorf("send compress list: %w", err)
		}
	}
	debugf("[NEG] flush after send\n")
	if flusher, ok := w.(interface{ Flush() error }); ok {
		if err := flusher.Flush(); err != nil {
			return "", "", fmt.Errorf("flush negotiation send: %w", err)
		}
	}
	if checksumList != "" {
		serverList, err := readVString(r)
		if err != nil {
			return "", "", fmt.Errorf("read server checksum list: %w", err)
		}
		debugf("[NEG] recv checksum list=%q\n", serverList)
		checksum, err = pickChoice(parseChoiceList(checksumList), parseChoiceList(serverList))
		if err != nil {
			return "", "", err
		}
	}
	if compressList != "" {
		serverList, err := readVString(r)
		if err != nil {
			return "", "", fmt.Errorf("read server compress list: %w", err)
		}
		debugf("[NEG] recv compress list=%q\n", serverList)
		compress, err = pickChoice(parseChoiceList(compressList), parseChoiceList(serverList))
		if err != nil {
			return "", "", err
		}
	}
	return checksum, compress, nil
}

// joinChoices 把候选名用空格连接为线上列表字符串。
func joinChoices(names []string) string {
	return strings.Join(names, " ")
}
