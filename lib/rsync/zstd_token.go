package rsync

import (
	"fmt"
	"io"
	"sync"
	"time"

	"github.com/klauspost/compress/zstd"
)

// zstd 压缩 token 流（对应 token.c:send_zstd_token / recv_zstd_token，
// rsync 3.2+ 压缩协商选择 zstd 时使用）。
//
// 与 zlib (deflate) 路径的关键差异：
//   - literal 数据进入持久的 zstd 流（会话级一帧流到底，e_flush 逐 chunk 冲刷），
//     match token 不进入压缩流（zstd literal 不回溯 match 内容，无需字典同步）；
//   - envelope 与 deflate 完全一致：DEFLATED_DATA(0x40) flag + 14 位长度；
//   - 文件以 END_FLAG 结束，压缩流状态跨文件延续。
//
// 接收端顺序保证（C 端 r_inflating 状态机）：每个 literal chunk 由
// ZSTD_e_flush 完整冲刷后才会发出 match flag，因此 match 内容在 zstd 块
// 边界之后，zstd 内部块不会跨越 match 边界。这允许接收端把整个文件的
// 压缩段攒齐后一次性解码：literal 流总长 = 文件大小 - Σmatch 长度，
// 且每个 match 在 literal 流中的位置 = 块号*块长 - 之前 match 的累计长度
// （sender 的 last_match 对齐 basis 块网格），全部解析期可确定。

// envelopeWriter 把任意输出切成 ≤MAX_DATA_CNT 的 DEFLATED_DATA 块。
type envelopeWriter struct {
	inner io.Writer
}

func (e *envelopeWriter) Write(p []byte) (int, error) {
	total := len(p)
	for len(p) > 0 {
		n := len(p)
		if n > MAX_DATA_CNT {
			n = MAX_DATA_CNT
		}
		buf := make([]byte, 2+n)
		buf[0] = DEFLATED_DATA + byte(n>>8)
		buf[1] = byte(n & 0xFF)
		copy(buf[2:], p[:n])
		if _, err := e.inner.Write(buf); err != nil {
			return total - len(p), err
		}
		p = p[n:]
	}
	return total, nil
}

// ZstdTokenWriter 写 zstd 压缩 token 流（push 方向，gosync=sender）。
// 接口与 CompressedTokenWriter 对齐，便于发送端按协商结果选择实现。
//
// 关键：zstd encoder 的输出经 envelopeWriter 包装成 DEFLATED_DATA 块，
// 而 END_FLAG / match flag 必须直接写原始 mplex writer（不包装）。
// 二者必须用不同的 writer，否则 flag 会被误包成 DEFLATED_DATA，导致
// 接收端把它当压缩数据或 match token 解析（曾致 "Invalid block index"）。
type ZstdTokenWriter struct {
	raw    io.Writer // 原始 mplex：写 END_FLAG / match flag（不经 envelope）
	ew     *envelopeWriter
	enc    *zstd.Encoder
	closed bool
}

// NewZstdTokenWriter 创建 zstd token 流 writer。
// level=3 对齐 ZSTD_CLEVEL_DEFAULT（默认压缩级别），关闭 CRC 校验帧尾。
func NewZstdTokenWriter(w io.Writer) (*ZstdTokenWriter, error) {
	ew := &envelopeWriter{inner: w}
	enc, err := zstd.NewWriter(ew,
		zstd.WithEncoderLevel(3),
		zstd.WithEncoderConcurrency(1),
		zstd.WithEncoderCRC(false), // C rsync 的 zstd 流无 CRC 帧尾
	)
	if err != nil {
		return nil, err
	}
	return &ZstdTokenWriter{raw: w, ew: ew, enc: enc}, nil
}

// WriteLiteral 写入 literal 数据：进入 zstd 流并立即 e_flush
// （对应 C 每个 literal token 的 compressStream2(ZSTD_e_flush)），
// 输出经 envelopeWriter 变为 DEFLATED_DATA 块。
func (w *ZstdTokenWriter) WriteLiteral(data []byte) error {
	if len(data) == 0 {
		return nil
	}
	if _, err := w.enc.Write(data); err != nil {
		return err
	}
	// e_flush 语义：保证该 chunk 的压缩输出全部落到线上，
	// 使 match flag 前的 zstd 块完整（接收端顺序依赖此保证）
	return w.enc.Flush()
}

// WriteMatchToken 写 match token（数据不进压缩流，仅 flush 保证顺序）。
func (w *ZstdTokenWriter) WriteMatchToken(token int, matchedData []byte) error {
	if err := w.enc.Flush(); err != nil {
		return err
	}
	buf := make([]byte, 5)
	buf[0] = TOKEN_LONG
	putUint32le(buf[1:5], uint32(token))
	_, err := w.raw.Write(buf)
	return err
}

// WriteEnd 冲刷压缩段后写 END_FLAG（压缩流状态延续到下一个文件）。
// END_FLAG 直接写 raw，不经 envelopeWriter（否则会被误包成 DEFLATED_DATA）。
func (w *ZstdTokenWriter) WriteEnd() error {
	if err := w.enc.Flush(); err != nil {
		return err
	}
	_, err := w.raw.Write([]byte{END_FLAG})
	return err
}

// Close 会话结束时调用。C rsync 的 zstd sender 在会话结束时只 free 上下文、
// 不写 ZSTD_e_end 帧尾（所有文件已由 WriteEnd 的 END_FLAG 划分）。
// 为避免 klauspost enc.Close() 产生的帧尾字节污染协议流（曾致 receiver
// generator "code 12 / connection unexpectedly closed"），这里把 encoder
// 输出切到 discard 后关闭：Flush 已在 WriteEnd 完成，此刻无待写压缩数据。
func (w *ZstdTokenWriter) Close() error {
	if w.closed {
		return nil
	}
	w.closed = true
	w.ew.inner = io.Discard
	return w.enc.Close()
}

func putUint32le(b []byte, v uint32) {
	b[0] = byte(v)
	b[1] = byte(v >> 8)
	b[2] = byte(v >> 16)
	b[3] = byte(v >> 24)
}

// zstdFeedReader 是一个阻塞式字节源：Feed 追加压缩字节并唤醒读者，
// Read 在无数据时阻塞等待。用它替代 io.Pipe——io.Pipe 的 Write 会阻塞
// 直到读端消费，而同一 goroutine 里 Feed 先于 readLiteral 调用会死锁。
type zstdFeedReader struct {
	mu       sync.Mutex
	cond     *sync.Cond
	buf      []byte
	eof      bool
	consumed int64 // decoder 已读走的字节数（供 feedOne 同步）
}

func newZstdFeedReader() *zstdFeedReader {
	r := &zstdFeedReader{}
	r.cond = sync.NewCond(&r.mu)
	return r
}

func (r *zstdFeedReader) Read(p []byte) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for len(r.buf) == 0 && !r.eof {
		r.cond.Wait() // 释放锁并等待 Feed 唤醒
	}
	if len(r.buf) == 0 && r.eof {
		return 0, io.EOF
	}
	n := copy(p, r.buf)
	r.buf = r.buf[n:]
	r.consumed += int64(n)
	return n, nil
}

func (r *zstdFeedReader) Feed(b []byte) error {
	r.mu.Lock()
	r.buf = append(r.buf, b...)
	r.cond.Signal()
	r.mu.Unlock()
	return nil
}

// fullyConsumed 报告 decoder 是否已读走截至 now 的所有输入。
func (r *zstdFeedReader) fullyConsumed(now int64) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.consumed >= now
}

func (r *zstdFeedReader) consumedCount() int64 {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.consumed
}

func (r *zstdFeedReader) Close() {
	r.mu.Lock()
	r.eof = true
	r.cond.Broadcast()
	r.mu.Unlock()
}

// zstdSessionReader 是 pull 方向的会话级 zstd 解码器：
// 压缩段跨文件连续（一帧到底），因此解码器与会话同生命周期。
//
// 后台 goroutine 持续从 decoder 读出 literal 输出到 outCh；主 goroutine
// 按 token 顺序处理：每喂入一个 DEFLATED_DATA 块，等待 decoder 消化完该块
// 输入（fed/consumed 同步）后，从 outCh drain 出该块产生的 literal 字节，
// 直接按 token 顺序 append。这样重建顺序与 lz4 一致，避免"攒齐后按位置
// 插入 match"模型的 dPos 推算错误。
type zstdSessionReader struct {
	src    *zstdFeedReader
	dec    *zstd.Decoder
	outCh  chan []byte
	errCh  chan error
	fed    int64
	closed bool
}

func newZstdSessionReader() *zstdSessionReader {
	src := newZstdFeedReader()
	dec, err := zstd.NewReader(src, zstd.WithDecoderConcurrency(1))
	if err != nil {
		return nil
	}
	z := &zstdSessionReader{
		src:   src,
		dec:   dec,
		outCh: make(chan []byte, 64),
		errCh: make(chan error, 1),
	}
	go z.pump()
	return z
}

// pump 持续解码：把 decoder 输出按块投递到 outCh。
func (z *zstdSessionReader) pump() {
	defer close(z.outCh)
	buf := make([]byte, 32*1024)
	for {
		n, err := z.dec.Read(buf)
		if n > 0 {
			b := make([]byte, n)
			copy(b, buf[:n])
			z.outCh <- b
		}
		if err != nil {
			if err != io.EOF {
				z.errCh <- err
			}
			return
		}
	}
}

// feedLiteral 喂入一个 DEFLATED_DATA 块的压缩载荷，返回该块解压出的
// literal 字节（按 token 顺序直接 append 到输出）。
func (z *zstdSessionReader) feedLiteral(comp []byte) ([]byte, error) {
	if len(comp) == 0 {
		return nil, nil
	}
	z.fed += int64(len(comp))
	if err := z.src.Feed(comp); err != nil {
		return nil, err
	}
	// 等待 decoder 读走本次喂入的全部输入；随后 drain 已产生的输出。
	stallDeadline := time.Now().Add(3 * time.Second)
	for !z.src.fullyConsumed(z.fed) {
		if time.Now().After(stallDeadline) {
			debugf("[ZSTD] stalled: fed=%d consumed=%d\n", z.fed, z.src.consumedCount())
			return nil, fmt.Errorf("zstd decoder stalled")
		}
		select {
		case err := <-z.errCh:
			return nil, err
		case <-time.After(10 * time.Millisecond):
		}
	}
	var out []byte
	for {
		select {
		case b := <-z.outCh:
			out = append(out, b...)
		default:
			return out, nil // 输出暂尽
		}
	}
}

func (z *zstdSessionReader) Close() {
	if z.closed {
		return
	}
	z.closed = true
	z.src.Close()
	z.dec.Close()
}

// zstdReadFile 解析一个文件的压缩 token 流并按 token 顺序重建内容。
// raw 为 mplex（envelope 之外直接读 flag/END/match 头）。
// basisData/blength/remainder 供 match 还原；fileSize 用于最终长度校验。
//
// 与 lz4 一致按 token 顺序处理：DEFLATED_DATA 块喂入会话 decoder，解出的
// literal 字节直接 append；match token 从 basis 复制对应块后 append。
// 由于 zstd 压缩是会话级（literal 段跨 DEFLATED_DATA 块），feedLiteral 会
// 等待 decoder 消化完每个块并 drain 出该块 literal，保证 append 顺序正确。
func zstdReadFile(raw io.Reader, z *zstdSessionReader, basisData []byte, blength, remainder, fileSize int) ([]byte, error) {
	var out []byte

	rxToken := int32(0)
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
		return int32(uint32(b[0]) | uint32(b[1])<<8 | uint32(b[2])<<16 | uint32(b[3])<<24), nil
	}
	readByte2 := func() (byte, byte, error) {
		a, err := readByte()
		if err != nil {
			return 0, 0, err
		}
		b, err := readByte()
		return a, b, err
	}
	emitMatch := func(idx int32) error {
		if len(basisData) == 0 {
			return fmt.Errorf("zstd stream has match token but no basis data")
		}
		off := int(idx) * blength
		blockLen := blength
		if remainder > 0 && off+blength >= len(basisData) {
			blockLen = remainder
		}
		if off < 0 || off+blockLen > len(basisData) || off+blockLen < off {
			return fmt.Errorf("zstd match token %d out of basis range (basis=%d)", idx, len(basisData))
		}
		out = append(out, basisData[off:off+blockLen]...)
		return nil
	}

	for {
		flag, err := readByte()
		if err != nil {
			return nil, fmt.Errorf("read zstd flag: %w", err)
		}
		if (flag & 0xC0) == DEFLATED_DATA {
			lo, err := readByte()
			if err != nil {
				return nil, fmt.Errorf("read zstd length: %w", err)
			}
			n := int(flag&0x3F)<<8 | int(lo)
			if n < 0 || n > MAX_DATA_CNT {
				return nil, fmt.Errorf("bad zstd block size: %d", n)
			}
			blk := make([]byte, n)
			if _, err := io.ReadFull(raw, blk); err != nil {
				return nil, fmt.Errorf("read zstd data: %w", err)
			}
			lit, err := z.feedLiteral(blk)
			if err != nil {
				return nil, err
			}
			out = append(out, lit...)
			continue
		}
		if flag == END_FLAG {
			break
		}

		nTokens, err := parseCompressedMatchToken(flag, &rxToken, readInt32, readByte2)
		if err != nil {
			return nil, fmt.Errorf("zstd: %w", err)
		}
		for i := int32(0); i < nTokens; i++ {
			if err := emitMatch(rxToken); err != nil {
				return nil, err
			}
			rxToken++
		}
		rxToken--
	}

	if fileSize >= 0 && len(out) != fileSize {
		return nil, fmt.Errorf("zstd rebuilt size %d != expected %d", len(out), fileSize)
	}
	return out, nil
}
