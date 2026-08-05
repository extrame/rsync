package rsync

import (
	"bytes"
	"compress/flate"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
)

// rsync 压缩 token 流的协议常量（对应 token.c）
const (
	END_FLAG      = 0x00
	TOKEN_LONG    = 0x20
	TOKENRUN_LONG = 0x21
	DEFLATED_DATA = 0x40
	TOKEN_REL     = 0x80
	TOKENRUN_REL  = 0xC0
	MAX_DATA_CNT  = 16383 // (1<<14)-1
)

// 单个 deflate 块最多承载的明文字节数
// 确保压缩后字节数 ≤ MAX_DATA_CNT
const deflateBlockSize = 8192

// CompressedTokenWriter 写 rsync 压缩 token 流
//
// 协议（对应 token.c:send_deflated_token）：
//   - literal 数据通过 raw deflate 压缩，以 DEFLATED_DATA 块发送
//   - deflate 流是持久的（块之间保持历史状态）
//   - match token 以 TOKEN_LONG 发送
//   - 最后以 END_FLAG 结束
//
// DEFLATED_DATA 块格式：
//   [0x40 + (n>>8), n&0xFF, ...n 字节 raw deflate 数据]
// 注意：n 字节的 deflate 数据不包含 sync flush 的最后 4 字节 (00 00 ff ff)
type CompressedTokenWriter struct {
	inner      io.Writer
	deflater   *flate.Writer
	outBuf     bytes.Buffer
	literalBuf bytes.Buffer
}

// NewCompressedTokenWriter 创建一个压缩 token 流 writer
// 使用持久的 raw deflate 流（与 rsync C 端一致）
func NewCompressedTokenWriter(w io.Writer, level int) (*CompressedTokenWriter, error) {
	if level <= 0 || level > 9 {
		level = flate.DefaultCompression
	}
	ctw := &CompressedTokenWriter{inner: w}
	fw, err := flate.NewWriter(&ctw.outBuf, level)
	if err != nil {
		return nil, err
	}
	ctw.deflater = fw
	return ctw, nil
}

// WriteLiteral 写入 literal 数据（会被 deflate 压缩）
func (cw *CompressedTokenWriter) WriteLiteral(data []byte) error {
	if len(data) == 0 {
		return nil
	}
	cw.literalBuf.Write(data)
	for cw.literalBuf.Len() >= deflateBlockSize {
		if err := cw.flushLiteralBlock(cw.literalBuf.Next(deflateBlockSize)); err != nil {
			return err
		}
	}
	return nil
}

// WriteMatchToken 写入一个 match token（TOKEN_LONG 格式）
// token: 0-based block index
// matchedData: the matched block's data, fed to the deflater to update its
// dictionary (equivalent to C's Z_INSERT_ONLY in send_deflated_token).
// This is essential: the receiver copies the same data into its inflater's
// dictionary, so both sides stay in sync for decompressing subsequent literals.
func (cw *CompressedTokenWriter) WriteMatchToken(token int, matchedData []byte) error {
	// 先 flush 所有 pending literal 数据
	if err := cw.flushAllLiterals(); err != nil {
		return err
	}

	// Feed matched data to deflater to update dictionary (Z_INSERT_ONLY equivalent).
	// The C code uses Z_INSERT_ONLY which produces no output (or discarded output
	// with system zlib). In Go we write + Flush, then discard all output.
	// Both sender and receiver update their dictionaries with the same data,
	// so subsequent literal compression/decompression stays consistent.
	if len(matchedData) > 0 {
		if _, err := cw.deflater.Write(matchedData); err != nil {
			return err
		}
		if err := cw.deflater.Flush(); err != nil {
			return err
		}
		// Discard all output — dictionary update only, no wire data
		cw.outBuf.Reset()
	}

	// 写 TOKEN_LONG flag
	if _, err := cw.inner.Write([]byte{TOKEN_LONG}); err != nil {
		return err
	}
	// 写 4 字节 LE int32 token 值
	tokenBuf := make([]byte, 4)
	binary.LittleEndian.PutUint32(tokenBuf, uint32(token))
	_, err := cw.inner.Write(tokenBuf)
	return err
}

// WriteEnd 写入结束标记（END_FLAG）
func (cw *CompressedTokenWriter) WriteEnd() error {
	// 先 flush 所有 pending literal 数据
	if err := cw.flushAllLiterals(); err != nil {
		return err
	}
	// 写 END_FLAG
	fmt.Fprintf(os.Stderr, "[DEFLATE] writing END_FLAG\n")
	_, err := cw.inner.Write([]byte{END_FLAG})
	return err
}

// drainOutputBlocks 从 outBuf 中按 MAX_DATA_CNT 切出多个 DEFLATED_DATA 块并写出。
// isFinal=true 时，最后（或唯一）一块末尾减掉 Z_SYNC_FLUSH 的 4 个尾字节。
func (cw *CompressedTokenWriter) drainOutputBlocks(isFinal bool) error {
	compressed := cw.outBuf.Bytes()
	if len(compressed) == 0 {
		fmt.Fprintf(os.Stderr, "[DEFLATE] drainOutputBlocks(isFinal=%v): outBuf empty\n", isFinal)
		return nil
	}
	origLen := len(compressed)
	if isFinal {
		if len(compressed) < 4 {
			return errors.New("compressed block too short to strip sync flush tail")
		}
		compressed = compressed[:len(compressed)-4]
	}
	fmt.Fprintf(os.Stderr, "[DEFLATE] drainOutputBlocks(isFinal=%v): outBuf=%d bytes, after strip=%d bytes\n",
		isFinal, origLen, len(compressed))

	blockNum := 0
	for len(compressed) > 0 {
		n := len(compressed)
		if n > MAX_DATA_CNT {
			n = MAX_DATA_CNT
		}
		// 注意：C 端中间块（Z_NO_FLUSH）不剥 4 字节，最后块（Z_SYNC_FLUSH）剥 4 字节
		// 我们在 isFinal 时才剥 4 字节，符合 C 行为
		hdr := []byte{DEFLATED_DATA + byte(n>>8), byte(n & 0xFF)}
		buf := make([]byte, 2+n)
		copy(buf[0:2], hdr)
		copy(buf[2:], compressed[:n])
		fmt.Fprintf(os.Stderr, "[DEFLATE] writing DEFLATED_DATA block=%d size=%d flag=0x%02x\n",
			blockNum, n, hdr[0])
		if _, err := cw.inner.Write(buf); err != nil {
			return err
		}
		compressed = compressed[n:]
		blockNum++
	}
	cw.outBuf.Reset()
	return nil
}

// flushLiteralBlock 压缩一段 literal 数据（中间块）并输出所有当前可用的 DEFLATED_DATA 块。
// 注意：中间块不做 Z_SYNC_FLUSH，也不剥 4 字节 sync flush 尾，
// 与 C send_deflated_token 循环中 flush=Z_NO_FLUSH 的行为一致。
func (cw *CompressedTokenWriter) flushLiteralBlock(plain []byte) error {
	if _, err := cw.deflater.Write(plain); err != nil {
		return err
	}
	// Write 之后 flate 内部可能已产生压缩字节；不 Flush，保持 C 的 Z_NO_FLUSH 语义
	return cw.drainOutputBlocks(false)
}

// flushAllLiterals flush 所有剩余的 literal 数据。
// 最后一段输出完后做 Z_SYNC_FLUSH，并在最终块上剥掉 4 字节 sync flush 尾，
// 与 C send_deflated_token 中 nb==0 && token!=-2 时 flush=Z_SYNC_FLUSH n-=4 一致。
func (cw *CompressedTokenWriter) flushAllLiterals() error {
	for cw.literalBuf.Len() > 0 {
		chunk := cw.literalBuf.Next(deflateBlockSize)
		// 最后一个 chunk 在循环结束后再 Flush
		if cw.literalBuf.Len() == 0 {
			// 最后一块：先 Write，再 Flush，再剥 4 字节
			if _, err := cw.deflater.Write(chunk); err != nil {
				return err
			}
			if err := cw.deflater.Flush(); err != nil {
				return err
			}
			return cw.drainOutputBlocks(true)
		}
		// 非最后 chunk：Z_NO_FLUSH 语义
		if err := cw.flushLiteralBlock(chunk); err != nil {
			return err
		}
	}
	// literalBuf 为空：说明之前已经 flush 完了，但仍需要对之前 pending 的输出做最终 Flush+剥尾
	if err := cw.deflater.Flush(); err != nil {
		return err
	}
	return cw.drainOutputBlocks(true)
}

// Close 关闭压缩流
func (cw *CompressedTokenWriter) Close() error {
	return cw.deflater.Close()
}

// CompressedTokenReader 读 rsync 压缩 token 流
//
// 实现策略（对应 token.c:recv_deflated_token）：
//   - 使用持久 raw deflate inflater（flate.NewReader 即 raw deflate）
//   - 每个文件开始时 Reset inflater（对应 C 的 inflateReset）
//   - 预读所有 DEFLATED_DATA 块直到 END_FLAG，每个块后补回 sender 去掉的
//     sync flush 4 字节 (00 00 ff ff)，末尾追加 final empty stored block
//     (01 00 00 ff ff) 让 inflater 正确结束
//   - 跨块历史字典由持久 inflater 自然保持
//
// 限制：当前不支持 TOKEN_LONG / TOKENRUN_LONG（match token），
//      因为预读 DEFLATED_DATA 块会跳过 token 之间的位置信息。
//      whole-file literal 传输（count=0）场景下不会出现 match token。
type CompressedTokenReader struct {
	raw         io.Reader
	inflater    io.ReadCloser // 持久 raw deflate inflater
	pending     bytes.Buffer  // 解压后待返回的 literal 数据
	decompressed bool         // 当前文件是否已解压完所有块
	done        bool          // 已返回 END_FLAG，后续调用返回 io.EOF
}

// NewCompressedTokenReader 创建压缩 token 流 reader
func NewCompressedTokenReader(r io.Reader) (*CompressedTokenReader, error) {
	// flate.NewReader 返回 raw deflate reader（无 zlib header），与 C sender 一致
	return &CompressedTokenReader{
		raw:      r,
		inflater: flate.NewReader(bytes.NewReader(nil)),
	}, nil
}

// ResetFile 每个文件开始时调用，重置 inflater 和内部状态
// 对应 C 代码 recv_deflated_token 中 r_init 状态的 inflateReset
func (cr *CompressedTokenReader) ResetFile(r io.Reader) {
	cr.raw = r
	cr.pending.Reset()
	cr.decompressed = false
	cr.done = false
}

// readAllDeflatedBlocks 预读所有 DEFLATED_DATA 块直到 END_FLAG
// 返回拼接后的压缩数据 buffer（每块后已补回 sync flush 4 字节）
func (cr *CompressedTokenReader) readAllDeflatedBlocks() (bytes.Buffer, error) {
	var compressedBuf bytes.Buffer
	flagBuf := make([]byte, 1)
	for {
		if _, err := io.ReadFull(cr.raw, flagBuf); err != nil {
			return compressedBuf, fmt.Errorf("read deflated flag: %w", err)
		}
		flag := flagBuf[0]

		if flag == END_FLAG {
			return compressedBuf, nil
		}

		if (flag & 0xC0) == DEFLATED_DATA {
			// 读取低 8 位长度
			lowByte := make([]byte, 1)
			if _, err := io.ReadFull(cr.raw, lowByte); err != nil {
				return compressedBuf, fmt.Errorf("read deflated length: %w", err)
			}
			n := int(flag&0x3F)<<8 | int(lowByte[0])
			if n < 0 || n > MAX_DATA_CNT {
				return compressedBuf, fmt.Errorf("bad deflated block size: %d", n)
			}
			// 读取压缩数据
			compressed := make([]byte, n)
			if _, err := io.ReadFull(cr.raw, compressed); err != nil {
				return compressedBuf, fmt.Errorf("read deflated data: %w", err)
			}
			compressedBuf.Write(compressed)
			// 补回 sender 去掉的 sync flush 4 字节 (00 00 ff ff)
			// 对应 token.c:send_deflated_token 中的 n -= 4（sender 端去掉）
			// receiver 端必须补回才能让 inflater 正确处理 sync flush
			compressedBuf.Write([]byte{0x00, 0x00, 0xff, 0xff})
			continue
		}

		if flag == TOKEN_LONG || flag == TOKENRUN_LONG {
			return compressedBuf, fmt.Errorf("match token (flag=0x%02x) not supported in batch decompress mode", flag)
		}
		return compressedBuf, fmt.Errorf("unknown flag byte: 0x%02x", flag)
	}
}

// decompressAll 预读并解压所有 DEFLATED_DATA 块到 pending
func (cr *CompressedTokenReader) decompressAll() error {
	compressedBuf, err := cr.readAllDeflatedBlocks()
	if err != nil {
		return err
	}

	// 追加 final empty stored block，让 inflater 正确识别流结束
	// 格式: BFINAL=1, BTYPE=00 (stored), LEN=0, NLEN=0xffff
	// 这样 inflater 消费完后返回 Z_STREAM_END (io.EOF)，不会报 ErrUnexpectedEOF
	compressedBuf.Write([]byte{0x01, 0x00, 0x00, 0xff, 0xff})

	// Reset inflater 到新的输入（复用 inflater 对象，避免重复分配）
	resetter, ok := cr.inflater.(flate.Resetter)
	if !ok {
		return errors.New("inflater does not support Reset")
	}
	if err := resetter.Reset(bytes.NewReader(compressedBuf.Bytes()), nil); err != nil {
		return fmt.Errorf("reset inflater: %w", err)
	}

	// 读取所有解压数据到 pending
	if _, err := io.Copy(&cr.pending, cr.inflater); err != nil {
		return fmt.Errorf("decompress: %w", err)
	}

	cr.decompressed = true
	return nil
}

// NextToken 读取下一个 token
// 返回值:
//   >0: literal 数据长度（data 指向新分配的数据）
//   <0: match token（-1 - token），当前不支持
//    0: 结束（END_FLAG）
//   err: io.EOF 表示已无更多数据（在返回 0 之后再次调用时）
func (cr *CompressedTokenReader) NextToken() (int, []byte, error) {
	if cr.done {
		return 0, nil, io.EOF
	}

	// 如果尚未解压，预读所有块并解压
	if !cr.decompressed {
		if err := cr.decompressAll(); err != nil {
			return 0, nil, err
		}
	}

	// 从 pending 分块返回 literal 数据
	if cr.pending.Len() > 0 {
		const chunkSize = 65536
		n := chunkSize
		if cr.pending.Len() < n {
			n = cr.pending.Len()
		}
		data := make([]byte, n)
		read, _ := cr.pending.Read(data)
		return read, data[:read], nil
	}

	// pending 为空且已解压完，返回 0 表示 END_FLAG
	cr.done = true
	return 0, nil, nil
}
