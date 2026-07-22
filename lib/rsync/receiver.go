package rsync

import (
	"encoding/binary"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/gosync/gosync/lib/checksum"
)

type Receiver struct {
	reader        io.Reader
	writer        io.Writer
	mplex         *MultiplexedReader
	proto         int
	compatFlags   int32
	checksumSeed  uint32
	checksummer   *checksum.Checksum
	blockSize     int
	outputDir     string
}

func NewReceiver(r io.Reader, w io.Writer, outputDir string) *Receiver {
	return &Receiver{
		reader:      r,
		writer:      w,
		mplex:       NewMultiplexedReader(r),
		proto:       30,
		blockSize:   700,
		checksummer: checksum.New(),
		outputDir:   outputDir,
	}
}

func (r *Receiver) Handshake() error {
	proto := make([]byte, 4)
	if _, err := io.ReadFull(r.reader, proto); err != nil {
		return fmt.Errorf("read protocol: %w", err)
	}
	remoteProto := binary.LittleEndian.Uint32(proto)

	if remoteProto > uint32(r.proto) {
		r.proto = int(remoteProto)
	}

	_, err := r.writer.Write(proto)
	if err != nil {
		return fmt.Errorf("send protocol: %w", err)
	}

	compatFlags := int32(CF_VARINT_FLIST_FLAGS | CF_ICONV)
	if r.proto >= 31 {
		compatFlags |= CF_COMPRESS_LEVEL
	}
	encodedFlags := EncodeVarint(compatFlags)
	_, err = r.writer.Write(encodedFlags)
	if err != nil {
		return fmt.Errorf("send compat_flags: %w", err)
	}

	r.compatFlags = compatFlags

	seedBuf := make([]byte, 4)
	binary.LittleEndian.PutUint32(seedBuf, uint32(os.Getpid()))
	r.checksumSeed = binary.LittleEndian.Uint32(seedBuf)
	_, err = r.writer.Write(seedBuf)
	if err != nil {
		return fmt.Errorf("send checksum_seed: %w", err)
	}

	return nil
}

func (r *Receiver) SendFilterRules() error {
	_, err := WriteMultiplexed(r.writer, make([]byte, 4))
	return err
}

func (r *Receiver) SendNdx(ndx int32) error {
	if r.proto < 30 {
		buf := make([]byte, 4)
		binary.LittleEndian.PutUint32(buf, uint32(ndx))
		_, err := r.writer.Write(buf)
		return err
	}

	if ndx == -1 {
		_, err := r.writer.Write([]byte{0})
		return err
	}
	if ndx == -2 {
		_, err := r.writer.Write([]byte{0xFF, 0x01})
		return err
	}
	if ndx < 0 {
		_, err := r.writer.Write([]byte{0xFF, byte(-ndx)})
		return err
	}
	if ndx >= 255 {
		return fmt.Errorf("NDX %d too large for byte encoding", ndx)
	}
	_, err := r.writer.Write([]byte{byte(ndx)})
	return err
}

func (r *Receiver) SendBlockMetadata(localPath string, fileSize int64) error {
	var count, blength, s2length, remainder int32

	if fileSize == 0 {
		count = 0
	} else {
		localData, err := os.ReadFile(localPath)
		if err != nil {
			count = 0
		} else {
			blength = int32(r.blockSize)
			s2length = 16
			count = int32(fileSize / int64(r.blockSize))
			if fileSize%int64(r.blockSize) != 0 {
				count++
			}
			remainder = int32(fileSize % int64(r.blockSize))
			if remainder == 0 && fileSize > 0 {
				remainder = int32(r.blockSize)
			}

			weakSums := make([]uint32, count)
			strongSums := make([][]byte, count)

			for i := int32(0); i < count; i++ {
				offset := int(i) * r.blockSize
				end := offset + r.blockSize
				if end > len(localData) {
					end = len(localData)
				}
				block := localData[offset:end]
				weakSums[i] = r.checksummer.WeakChecksum(block)
				sum := r.checksummer.MD4Sum(block)
				strongSums[i] = sum[:]
			}

			hdr := make([]byte, 16)
			binary.LittleEndian.PutUint32(hdr[0:4], uint32(count))
			binary.LittleEndian.PutUint32(hdr[4:8], uint32(blength))
			binary.LittleEndian.PutUint32(hdr[8:12], uint32(s2length))
			binary.LittleEndian.PutUint32(hdr[12:16], uint32(remainder))

			if _, err := WriteMultiplexed(r.writer, hdr); err != nil {
				return err
			}

			for i := 0; i < int(count); i++ {
				weakBuf := make([]byte, 4)
				binary.LittleEndian.PutUint32(weakBuf, weakSums[i])
				if _, err := WriteMultiplexed(r.writer, weakBuf); err != nil {
					return err
				}
				if _, err := WriteMultiplexed(r.writer, strongSums[i]); err != nil {
					return err
				}
			}
			return nil
		}
	}

	hdr := make([]byte, 16)
	binary.LittleEndian.PutUint32(hdr[0:4], uint32(count))
	binary.LittleEndian.PutUint32(hdr[4:8], uint32(blength))
	binary.LittleEndian.PutUint32(hdr[8:12], uint32(s2length))
	binary.LittleEndian.PutUint32(hdr[12:16], uint32(remainder))

	_, err := WriteMultiplexed(r.writer, hdr)
	return err
}

func (r *Receiver) ReceiveTokens(fileSize int64) ([]byte, error) {
	var result []byte

	if fileSize == 0 {
		return result, nil
	}

	for {
		buf := make([]byte, 4)
		if _, err := io.ReadFull(r.mplex, buf); err != nil {
			return nil, fmt.Errorf("read token: %w", err)
		}
		token := int32(binary.LittleEndian.Uint32(buf))

		if token == 0 {
			break
		}

		if token > 0 {
			data := make([]byte, token)
			if _, err := io.ReadFull(r.mplex, data); err != nil {
				return nil, fmt.Errorf("read literal data: %w", err)
			}
			result = append(result, data...)
		}
	}

	return result, nil
}

func (r *Receiver) ReceiveFileList() ([]FileToSend, error) {
	var files []FileToSend
	flReader := NewFileListReader(r.mplex, r.compatFlags)

	flist, err := flReader.ReadFileList()
	if err != nil {
		return nil, fmt.Errorf("read file list: %w", err)
	}

	for _, entry := range flist.Entries {
		files = append(files, FileToSend{
			Name:    entry.Name,
			Size:    entry.Size,
			Mode:    entry.Mode,
			ModTime: entry.ModTime,
		})
	}

	return files, nil
}

func (r *Receiver) ReceiveFiles() error {
	files, err := r.ReceiveFileList()
	if err != nil {
		return fmt.Errorf("receive file list: %w", err)
	}

	for i, file := range files {
		localPath := filepath.Join(r.outputDir, file.Name)

		if err := os.MkdirAll(filepath.Dir(localPath), 0755); err != nil {
			return fmt.Errorf("create dir for %s: %w", file.Name, err)
		}

		if err := r.SendNdx(int32(i)); err != nil {
			return fmt.Errorf("send ndx for %s: %w", file.Name, err)
		}

		if err := r.SendBlockMetadata(localPath, file.Size); err != nil {
			return fmt.Errorf("send block metadata for %s: %w", file.Name, err)
		}

		data, err := r.ReceiveTokens(file.Size)
		if err != nil {
			return fmt.Errorf("receive tokens for %s: %w", file.Name, err)
		}

		if err := os.WriteFile(localPath, data, os.FileMode(file.Mode&0777)); err != nil {
			return fmt.Errorf("write %s: %w", file.Name, err)
		}

		if err := os.Chtimes(localPath, time.Unix(file.ModTime, 0), time.Unix(file.ModTime, 0)); err != nil {
			return fmt.Errorf("set mtime for %s: %w", file.Name, err)
		}

		fmt.Printf("received: %s (%d bytes)\n", file.Name, len(data))
	}

	return r.SendNdx(-1)
}

func (r *Receiver) Run() error {
	if err := r.Handshake(); err != nil {
		return fmt.Errorf("handshake: %w", err)
	}

	if err := r.SendFilterRules(); err != nil {
		return fmt.Errorf("send filter rules: %w", err)
	}

	return r.ReceiveFiles()
}
