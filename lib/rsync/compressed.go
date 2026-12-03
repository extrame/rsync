package rsync

import (
	"bytes"
	"compress/flate"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"sync"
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

// parseCompressedMatchToken 解析 match token flag（token.c:recv_compressed_token_num），
// 供 deflate / zstd / lz4 三种压缩路径共用。
//
// run 位的编码与 token 类型相关（C 源码的移位技巧）：
//   - TOKEN_REL 类（0x80|r / 0xC0+r，r≤63）：run 位是 bit6（TOKENRUN_REL=0xC0）
//   - LONG 类（0x20 / 0x21）：run 位是 bit0（TOKENRUN_LONG=0x21）
//
// 注意：gosync 曾用 (flag>>6)&1 统一判定，对 TOKENRUN_LONG（0x21，bit6=0）
// 会漏检 run 导致流解析错位——本 helper 修正了这一点。
// 返回 run 长度（0 表示单 token）。
func parseCompressedMatchToken(flag byte, rxToken *int32,
	readInt32 func() (int32, error), readByte2 func() (byte, byte, error)) (int32, error) {

	isRel := flag&TOKEN_REL != 0
	if isRel {
		*rxToken += int32(flag & 0x3F)
	} else {
		v, err := readInt32()
		if err != nil {
			return 0, fmt.Errorf("read match token: %w", err)
		}
		*rxToken = v
	}
	runBit := false
	if isRel {
		runBit = flag&0x40 != 0
	} else {
		runBit = flag&0x01 != 0
	}
	if !runBit {
		// 无 run：该 flag 表示恰好 1 个 match（块号 *rxToken）。
		// 不能返回 0——否则调用方的 for 循环不 emit，导致漏块、文件变短。
		return 1, nil
	}
	lo, hi, err := readByte2()
	if err != nil {
		return 0, fmt.Errorf("read match run: %w", err)
	}
	n := int32(lo) | int32(hi)<<8
	if n <= 0 {
		return 0, fmt.Errorf("invalid match run: %d", n)
	}
	// 官方文档语义（token.c）：run flag 先经 recv_compressed_token_num
	// 返回 1 个 match（块号 *rxToken），再进入 r_running 状态由
	// recv_compressed_token_run 额外返回 n 个（块号依次 +1）。
	// 因此一个 run flag 共表示 n+1 个 match 块，调用方循环 emit 次数
	// 必须是 n+1；只返回 n 会漏掉每段的第一个块，导致文件变短。
	return n + 1, nil
}

// CompressedTokenWriter 写 rsync 压缩 token 流
//
// 协议（对应 token.c:send_deflated_token）：
//   - literal 数据通过 raw deflate 压缩，以 DEFLATED_DATA 块发送
//   - deflate 流是持久的（块之间保持历史状态）
//   - match token 以 TOKEN_LONG 发送
//   - 最后以 END_FLAG 结束
//
// DEFLATED_DATA 块格式：
//
//	[0x40 + (n>>8), n&0xFF, ...n 字节 raw deflate 数据]
//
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
	debugf("[DEFLATE] writing END_FLAG\n")
	_, err := cw.inner.Write([]byte{END_FLAG})
	return err
}

// drainOutputBlocks 从 outBuf 中按 MAX_DATA_CNT 切出多个 DEFLATED_DATA 块并写出。
// isFinal=true 时，最后（或唯一）一块末尾减掉 Z_SYNC_FLUSH 的 4 个尾字节。
func (cw *CompressedTokenWriter) drainOutputBlocks(isFinal bool) error {
	compressed := cw.outBuf.Bytes()
	if len(compressed) == 0 {
		debugf("[DEFLATE] drainOutputBlocks(isFinal=%v): outBuf empty\n", isFinal)
		return nil
	}
	origLen := len(compressed)
	if isFinal {
		if len(compressed) < 4 {
			return errors.New("compressed block too short to strip sync flush tail")
		}
		compressed = compressed[:len(compressed)-4]
	}
	debugf("[DEFLATE] drainOutputBlocks(isFinal=%v): outBuf=%d bytes, after strip=%d bytes\n",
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
		debugf("[DEFLATE] writing DEFLATED_DATA block=%d size=%d flag=0x%02x\n",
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

// CompressedTokenReader 读 rsync 压缩 token 流（流式实现）。
//
// 协议对应 token.c:recv_deflated_token / see_deflate_token：
//   - 压缩数据是持久的 raw deflate 流（deflateInit2 level -15，无 zlib 头），
//     DEFLATED_DATA 块直接按序喂入 inflater，块之间不补任何字节；
//     sender 在每个 token 边界做 Z_SYNC_FLUSH 并剥掉末尾 4 字节 (00 00 ff ff)，
//     zlib 状态机会缓存半截 sync 标记，后续块到达后自动接续。
//   - match token（TOKEN_LONG/TOKEN_REL/TOKENRUN_*）的内容通过
//     "fake stored block" 喂入 inflater 以进入解压历史（对应 C 的
//     see_deflate_token），保证后续 literal 的 deflate back-reference 正确。
//   - 在遇到非 DEFLATED_DATA 的 flag（match / END）时，deflate 位流处于
//     sync flush 中断点，必须补回 4 字节 (00 00 ff ff) 完成对齐。
//
// 因为 Go 的 flate.Reader 在输入耗尽时会阻塞等待更多输入，
// 这里用一个独立 goroutine 驱动 inflater：主 goroutine 按协议逐块
// Feed()，输出累积到共享缓冲，文件结束后 drain。
type CompressedTokenReader struct {
	raw     io.Reader
	src     *zstdFeedReader // 阻塞字节源：Feed 非阻塞追加，inflater 按需读
	mu      sync.Mutex
	outBuf  bytes.Buffer
	inflErr error
	doneCh  chan struct{}
	started bool
}

// NewCompressedTokenReader 创建压缩 token 流 reader
func NewCompressedTokenReader(r io.Reader) *CompressedTokenReader {
	return &CompressedTokenReader{raw: r}
}

// ResetFile 每个文件开始时调用：结束上一个文件的 inflater 流程，切换底层流
func (cr *CompressedTokenReader) ResetFile(r io.Reader) {
	cr.stopStream()
	cr.raw = r
}

// startStream 启动 inflater goroutine（每个文件一次）
func (cr *CompressedTokenReader) startStream() {
	cr.mu.Lock()
	cr.outBuf.Reset()
	cr.inflErr = nil
	cr.mu.Unlock()
	cr.src = newZstdFeedReader()
	cr.doneCh = make(chan struct{})
	go cr.pump()
	cr.started = true
}

// pump 驱动 raw deflate inflater，把解压输出累积到 outBuf
func (cr *CompressedTokenReader) pump() {
	defer close(cr.doneCh)
	inf := flate.NewReader(cr.src)
	defer inf.Close()
	buf := make([]byte, 65536)
	for {
		n, err := inf.Read(buf)
		if n > 0 {
			cr.mu.Lock()
			cr.outBuf.Write(buf[:n])
			cr.mu.Unlock()
		}
		if err != nil {
			// 正常收尾（喂了 BFINAL=1 的空 stored 块）返回 io.EOF；
			// 其余（含 ErrUnexpectedEOF，说明流损坏）记录为错误。
			if err != io.EOF {
				cr.mu.Lock()
				cr.inflErr = err
				cr.mu.Unlock()
			}
			return
		}
	}
}

// stopStream 等待上一个文件的 inflater goroutine 退出
func (cr *CompressedTokenReader) stopStream() {
	if cr.started {
		<-cr.doneCh
		cr.started = false
	}
}

// Feed 向 inflater 输入流追加一段字节（DEFLATED_DATA 块 / fake stored / sync 标记）。
// 非阻塞：数据追加到阻塞字节源，inflater 按需读取（避免 delta 场景 feed
// 大量 stored 块时因无缓冲 channel 死锁）。
func (cr *CompressedTokenReader) Feed(b []byte) {
	cr.src.Feed(b)
}

// feedStored 把 data 以 fake stored deflate 块喂入 inflater（进入解压历史）。
// stored 块一次最多 0xFFFF 字节，超出时分多个块（对应 C see_deflate_token）。
func (cr *CompressedTokenReader) feedStored(data []byte) {
	for len(data) > 0 {
		n := len(data)
		if n > 0xFFFF {
			n = 0xFFFF
		}
		seg := data[:n]
		data = data[n:]
		hdr := []byte{0x00, byte(n), byte(n >> 8), byte(^n & 0xFF), byte((^(n >> 8)) & 0xFF)}
		cr.Feed(hdr)
		cr.Feed(seg)
	}
}

// drainStream 关闭输入、等待 inflate 完毕并返回全部输出
func (cr *CompressedTokenReader) drainStream() ([]byte, error) {
	if cr.started {
		cr.src.Close()
		cr.started = false
		<-cr.doneCh
	}
	cr.mu.Lock()
	defer cr.mu.Unlock()
	data := append([]byte(nil), cr.outBuf.Bytes()...)
	return data, cr.inflErr
}

// chanByteSource 把按块投递的字节段适配为 io.Reader；
// channel 关闭后返回 io.EOF（用于让 inflater 收尾）。
type chanByteSource struct {
	ch  chan []byte
	buf []byte
}

func (s *chanByteSource) Read(p []byte) (int, error) {
	for len(s.buf) == 0 {
		b, ok := <-s.ch
		if !ok {
			return 0, io.EOF
		}
		s.buf = b
	}
	n := copy(p, s.buf)
	s.buf = s.buf[n:]
	return n, nil
}

// ReadFileContents 读取一个文件的压缩 token 流并返回文件内容。
//
// 状态机镜像 token.c:recv_deflated_token：
//   - DEFLATED_DATA 块直接 Feed（不补字节）
//   - match token：解析块号（绝对 int32 或 TOKEN_REL 相对增量）与 run 长度，
//     把对应 basis 数据段以 fake stored 块喂入 inflater
//     （match 内容 == stored 原文 == 解压输出，直接进入结果流）
//   - 非 DEFLATED_DATA flag 出现前先补 0000ffff 完成中断的 sync flush
//   - END_FLAG 后喂 BFINAL=1 空 stored 块让 inflate 干净结束
//
// basisData 为本地 basis 数据（match 内容来源；全 literal 传输时可为 nil）。
func (cr *CompressedTokenReader) ReadFileContents(raw io.Reader, basisData []byte, blength int, remainder int) ([]byte, error) {
	cr.ResetFile(raw)
	cr.startStream()
	defer func() {
		if cr.started {
			// 错误路径：关闭输入让 pump 退出，避免 goroutine 泄漏
			cr.src.Close()
			cr.started = false
			<-cr.doneCh
		}
	}()

	one := make([]byte, 1)
	readByte := func() (byte, error) {
		if _, err := io.ReadFull(raw, one); err != nil {
			return 0, err
		}
		return one[0], nil
	}
	readInt32 := func() (int32, error) {
		var b [4]byte
		if _, err := io.ReadFull(raw, b[:]); err != nil {
			return 0, err
		}
		return int32(binary.LittleEndian.Uint32(b[:])), nil
	}

	emitMatch := func(idx int32) error {
		if len(basisData) == 0 {
			return fmt.Errorf("compressed stream has match token but no basis data")
		}
		off := int(idx) * blength
		blockLen := blength
		if remainder > 0 && off+blength >= len(basisData) {
			blockLen = remainder
		}
		if off < 0 || off+blockLen > len(basisData) || off+blockLen < off {
			return fmt.Errorf("match token %d out of basis range (basis=%d)", idx, len(basisData))
		}
		cr.feedStored(basisData[off : off+blockLen])
		return nil
	}

	rxToken := int32(0)
	// pendingSync 标记 deflate 位流是否停在 sync flush 中断点（即刚收到过
	// DEFLATED_DATA 块）。只有此时遇到 match/END 才需补 00 00 ff ff 对齐；
	// C 端 recv_deflated_token 的 r_inflated 状态即此语义。若文件开头就是
	// match（无前置 literal），补对齐会写入多余字节导致 "corrupt input"。
	pendingSync := false
	for {
		flag, err := readByte()
		if err != nil {
			return nil, fmt.Errorf("read compressed flag: %w", err)
		}
		debugf("[DBG_CFLAG] flag=0x%02x pendingSync=%v\n", flag, pendingSync)

		if (flag & 0xC0) == DEFLATED_DATA {
			lo, err := readByte()
			if err != nil {
				return nil, fmt.Errorf("read deflated length: %w", err)
			}
			n := int(flag&0x3F)<<8 | int(lo)
			if n < 0 || n > MAX_DATA_CNT {
				return nil, fmt.Errorf("bad deflated block size: %d", n)
			}
			blk := make([]byte, n)
			if _, err := io.ReadFull(raw, blk); err != nil {
				return nil, fmt.Errorf("read deflated data: %w", err)
			}
			cr.Feed(blk)
			pendingSync = true
			continue
		}

		// 紧接 DEFLATED_DATA 的非数据 flag：补 4 字节完成中断的 sync flush。
		// 连续 match（run）之间不补——stored 块本身字节对齐。
		if pendingSync {
			cr.Feed([]byte{0x00, 0x00, 0xff, 0xff})
			pendingSync = false
		}

		if flag == END_FLAG {
			break
		}

		// match token 编号（token.c:recv_compressed_token_num，含 run 位修正）
		readByte2 := func() (byte, byte, error) {
			a, err := readByte()
			if err != nil {
				return 0, 0, err
			}
			b, err := readByte()
			return a, b, err
		}
		nTokens, err := parseCompressedMatchToken(flag, &rxToken, readInt32, readByte2)
		if err != nil {
			return nil, err
		}
		for i := int32(0); i < nTokens; i++ {
			if err := emitMatch(rxToken); err != nil {
				return nil, err
			}
			rxToken++
		}
		// 对齐 C 语义：处理完后 rxToken 停在最后一个块号
		rxToken--
	}

	// 结束：final empty stored block（BFINAL=1），inflate 返回 io.EOF
	cr.Feed([]byte{0x01, 0x00, 0x00, 0xff, 0xff})
	return cr.drainStream()
}
