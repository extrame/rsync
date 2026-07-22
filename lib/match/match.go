package match

import "github.com/gosync/gosync/lib/checksum"

const BLOCK_LENGTH = 700

type Block struct {
	Offset   int
	Checksum uint32
	Sum      []byte
	Data     []byte
}

type Match struct {
	Type MatchType
	Data []byte
}

type MatchType int

const (
	MatchLiteral MatchType = iota
	MatchBlock
	MatchEnd
)

type Matcher struct {
	blocks      []Block
	sums        map[uint32][]int
	strongSumLen int
}

func NewMatcher() *Matcher {
	return &Matcher{
		blocks:        []Block{},
		sums:          make(map[uint32][]int),
		strongSumLen:   checksum.MD4_DIGEST_LEN,
	}
}

func (m *Matcher) AddBlock(data []byte, offset int) {
	if len(data) < BLOCK_LENGTH {
		return
	}

	c := checksum.New()
	weakSum := c.WeakChecksum(data)
	strongSum := c.MD4Sum(data)

	block := Block{
		Offset:   offset,
		Checksum: weakSum,
		Sum:      strongSum[:],
		Data:     data[:BLOCK_LENGTH],
	}

	m.blocks = append(m.blocks, block)
	m.sums[weakSum] = append(m.sums[weakSum], len(m.blocks)-1)
}

func (m *Matcher) FindMatch(data []byte) []Match {
	matches := []Match{}
	offset := 0

	for offset+BLOCK_LENGTH <= len(data) {
		c := checksum.New()
		blockData := data[offset : offset+BLOCK_LENGTH]
		weakSum := c.WeakChecksum(blockData)

		if indices, ok := m.sums[weakSum]; ok {
			found := false
			for _, idx := range indices {
				if idx < len(m.blocks) {
					matches = append(matches, Match{Type: MatchBlock, Data: []byte("block")})
					offset += BLOCK_LENGTH
					found = true
					break
				}
			}
			if found {
				continue
			}
		}

		matches = append(matches, Match{Type: MatchLiteral, Data: data[offset : offset+1]})
		offset++
	}

	if offset < len(data) {
		matches = append(matches, Match{Type: MatchLiteral, Data: data[offset:]})
	}

	matches = append(matches, Match{Type: MatchEnd})
	return matches
}

type Generator struct {
	blkSize   int
	protocol int
}

func NewGenerator(blkSize int) *Generator {
	return &Generator{
		blkSize:   blkSize,
		protocol:  31,
	}
}

type Receiver struct {
	outputPath string
	protocol  int
}

func NewReceiver(outputPath string) *Receiver {
	return &Receiver{
		outputPath: outputPath,
		protocol:   31,
	}
}

type Sender struct {
	blkSize int
}

func NewSender(blkSize int) *Sender {
	return &Sender{
		blkSize: blkSize,
	}
}

type DeltaGenerator struct {
	blkSize  int
	protocol int
}

func NewDeltaGenerator(blkSize int) *DeltaGenerator {
	return &DeltaGenerator{
		blkSize:  blkSize,
		protocol: 31,
	}
}

func (g *DeltaGenerator) Generate(oldData, newData []byte) []Match {
	matcher := NewMatcher()

	for i := 0; i+BLOCK_LENGTH <= len(oldData); i += BLOCK_LENGTH {
		blockData := oldData[i : i+BLOCK_LENGTH]
		matcher.AddBlock(blockData, i)
	}

	return matcher.FindMatch(newData)
}
