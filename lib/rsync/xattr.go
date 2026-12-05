package rsync

// xattr wire 常量（xattrs.c）
const (
	// xattrMaxFullDatum 是「完整值」的长度上限；超过它的值上游只发送
	// XSTATE_ABBREV + 摘要，接收端需通过二次请求索取完整值
	// （xattrs.c:49 MAX_FULL_DATUM）。
	xattrMaxFullDatum = 32

	// xattrAbbrevSumLen 是缩写摘要的固定长度 16（MD5_DIGEST_LEN）。
	// 它不随协商算法变化：上游 compat.c:823 用 parse_csum_name(NULL, 0)，
	// proto>=30 恒返回 implied_checksum_md5，与 transfer checksum 无关。
	// 若误用协商长度（xxh64/xxh3 = 8），会少读 8 字节并带偏后续解析。
	xattrAbbrevSumLen = 16
)
