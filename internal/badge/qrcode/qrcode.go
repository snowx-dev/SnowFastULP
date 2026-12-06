// Package qrcode renders QR Code Model 2 symbols in byte mode with ECC
// level MEDIUM. It is a compact port of Project Nayuki's MIT-licensed QR
// Code generator (https://www.nayuki.io/page/qr-code-generator-library),
// reduced to the single path the badge needs: one byte-mode segment, MEDIUM
// ECC, the smallest version that fits within a caller-supplied cap, and
// automatic mask selection by the standard penalty score. Vendored on
// purpose — the badge must not grow a module dependency.
package qrcode

import "fmt"

// The badge caps the QR version so the module size stays scannable at the
// 504px output scale.
const MaxVersion = 40

// eccCwPerBlockM / numECBlocksM: Reed-Solomon codewords per block and block
// count for ECC MEDIUM, versions 1..40 (index 0 unused). Ported verbatim
// from the reference tables.
var eccCwPerBlockM = [41]int{0, 10, 16, 26, 18, 24, 16, 18, 22, 22, 26, 30, 22, 22, 24, 24, 28, 28, 26, 26, 26, 26, 28, 28, 28, 28, 28, 28, 28, 28, 28, 28, 28, 28, 28, 28, 28, 28, 28, 28, 28}

var numECBlocksM = [41]int{0, 1, 1, 1, 2, 2, 4, 4, 4, 5, 5, 5, 8, 9, 9, 10, 10, 11, 13, 14, 16, 17, 17, 18, 20, 21, 23, 25, 26, 28, 29, 31, 33, 35, 37, 38, 40, 43, 45, 47, 49}

// Code is an encoded QR symbol: an immutable square grid of dark/light
// modules.
type Code struct {
	version int
	size    int
	mask    int
	modules [][]bool
	isFunc  [][]bool
}

// Version returns the symbol's version number (1..40).
func (c *Code) Version() int { return c.version }

// Mask returns the mask pattern index applied to the symbol (0..7).
func (c *Code) Mask() int { return c.mask }

// Size returns the module grid side (version*4+17, 21..177).
func (c *Code) Size() int { return c.size }

// Module reports the color at (x, y); false (light) out of bounds.
func (c *Code) Module(x, y int) bool {
	return x >= 0 && y >= 0 && x < c.size && y < c.size && c.modules[y][x]
}

// NumDataCodewords returns the number of 8-bit data codewords (the byte
// budget before ECC) for the given version at ECC MEDIUM.
func NumDataCodewords(ver int) int {
	return numRawDataModules(ver)/8 - eccCwPerBlockM[ver]*numECBlocksM[ver]
}

// MaxPayload returns the largest byte-mode payload that fits version ver at
// ECC MEDIUM — the encoder's own acceptance limit (mode + char-count field
// bits included), not the raw codeword count. Budgets against this value can
// never pass the budget check and then fail Encode at the boundary.
func MaxPayload(ver int) int {
	cb := 8
	if ver >= 10 {
		cb = 16
	}
	return (NumDataCodewords(ver)*8 - 4 - cb) / 8
}

// numRawDataModules returns the data bits stored by a version's symbol after
// all function modules are excluded (includes remainder bits).
func numRawDataModules(ver int) int {
	result := (16*ver+128)*ver + 64
	if ver >= 2 {
		numAlign := ver/7 + 2
		result -= (25*numAlign-10)*numAlign - 55
		if ver >= 7 {
			result -= 36
		}
	}
	return result
}

// Encode builds the smallest QR Code of version ≤ maxVersion holding data in
// one byte-mode segment at ECC MEDIUM. An error means the data cannot fit
// any allowed version; callers are expected to shrink the data and retry.
func Encode(data []byte, maxVersion int) (*Code, error) {
	if maxVersion < 1 || maxVersion > MaxVersion {
		return nil, fmt.Errorf("qrcode: version cap %d out of range", maxVersion)
	}
	// Byte-mode segment: mode 0100 + char count (8 bits below version 10,
	// else 16) + the data bits. The count field width depends on the chosen
	// version, so probe each version with its own width.
	version := -1
	for v := 1; v <= maxVersion; v++ {
		cb := 8
		if v >= 10 {
			cb = 16
		}
		if 4+cb+8*len(data) <= NumDataCodewords(v)*8 {
			version = v
			break
		}
	}
	if version < 0 {
		return nil, fmt.Errorf("qrcode: %d bytes do not fit any version ≤ %d at ECC M", len(data), maxVersion)
	}
	countBits := 8
	if version >= 10 {
		countBits = 16
	}

	// Assemble the data bit stream: mode, count, payload, terminator,
	// byte-align pad, then the alternating pad codewords.
	var bb []bool
	appendBits := func(val, n int) {
		for i := n - 1; i >= 0; i-- {
			bb = append(bb, (val>>i)&1 == 1)
		}
	}
	capBits := NumDataCodewords(version) * 8
	appendBits(0x4, 4)
	appendBits(len(data), countBits)
	for _, b := range data {
		appendBits(int(b), 8)
	}
	term := capBits - len(bb)
	if term > 4 {
		term = 4
	}
	appendBits(0, term)
	for (capBits-len(bb))%8 != 0 {
		appendBits(0, 1)
	}
	for pad := 0; len(bb) < capBits; pad ^= 1 {
		if pad == 0 {
			appendBits(0xEC, 8)
		} else {
			appendBits(0x11, 8)
		}
	}
	dataCw := make([]byte, len(bb)/8)
	for i, bit := range bb {
		if bit {
			dataCw[i>>3] |= 1 << (7 - uint(i&7))
		}
	}

	c := &Code{version: version, size: version*4 + 17}
	c.modules = makeGrid(c.size)
	c.isFunc = makeGrid(c.size)
	c.drawFunctionPatterns()
	allCw := c.addECCAndInterleave(dataCw)
	c.drawCodewords(allCw)

	// Automatic mask selection by penalty score; the chosen mask is applied
	// once and the format bits rewritten for it.
	bestMask, bestPenalty := 0, -1
	for m := 0; m < 8; m++ {
		c.applyMask(m)
		c.drawFormatBits(m)
		p := c.penaltyScore()
		if bestPenalty < 0 || p < bestPenalty {
			bestMask, bestPenalty = m, p
		}
		c.applyMask(m) // XOR undoes itself
	}
	c.applyMask(bestMask)
	c.drawFormatBits(bestMask)
	c.mask = bestMask
	return c, nil
}

func makeGrid(n int) [][]bool {
	g := make([][]bool, n)
	for i := range g {
		g[i] = make([]bool, n)
	}
	return g
}

func (c *Code) setFunctionModule(x, y int, dark bool) {
	c.modules[y][x] = dark
	c.isFunc[y][x] = true
}

func (c *Code) drawFunctionPatterns() {
	// Timing patterns.
	for i := 0; i < c.size; i++ {
		c.setFunctionModule(6, i, i%2 == 0)
		c.setFunctionModule(i, 6, i%2 == 0)
	}
	// Finder patterns + separators (three corners).
	c.drawFinderPattern(3, 3)
	c.drawFinderPattern(c.size-4, 3)
	c.drawFinderPattern(3, c.size-4)
	// Alignment patterns.
	positions := c.alignmentPatternPositions()
	n := len(positions)
	for i := 0; i < n; i++ {
		for j := 0; j < n; j++ {
			if (i == 0 && j == 0) || (i == 0 && j == n-1) || (i == n-1 && j == 0) {
				continue // skip the three finder corners
			}
			c.drawAlignmentPattern(positions[i], positions[j])
		}
	}
	c.drawFormatBits(0) // dummy; overwritten after mask selection
	c.drawVersion()
}

func (c *Code) drawFormatBits(mask int) {
	// ECC MEDIUM carries format bits 0; BCH(15,5) code + the 0x5412 mask.
	data := mask
	rem := data
	for i := 0; i < 10; i++ {
		rem = (rem << 1) ^ ((rem >> 9) * 0x537)
	}
	bits := (data<<10 | rem) ^ 0x5412
	get := func(i int) bool { return bits&(1<<uint(i)) != 0 }
	for i := 0; i < 6; i++ {
		c.setFunctionModule(8, i, get(i))
	}
	c.setFunctionModule(8, 7, get(6))
	c.setFunctionModule(8, 8, get(7))
	c.setFunctionModule(7, 8, get(8))
	for i := 9; i < 15; i++ {
		c.setFunctionModule(14-i, 8, get(i))
	}
	for i := 0; i < 8; i++ {
		c.setFunctionModule(c.size-1-i, 8, get(i))
	}
	for i := 8; i < 15; i++ {
		c.setFunctionModule(8, c.size-15+i, get(i))
	}
	c.setFunctionModule(8, c.size-8, true) // always dark
}

func (c *Code) drawVersion() {
	if c.version < 7 {
		return
	}
	rem := c.version
	for i := 0; i < 12; i++ {
		rem = (rem << 1) ^ ((rem >> 11) * 0x1F25)
	}
	bits := c.version<<12 | rem
	for i := 0; i < 18; i++ {
		bit := bits&(1<<uint(i)) != 0
		a := c.size - 11 + i%3
		b := i / 3
		c.setFunctionModule(a, b, bit)
		c.setFunctionModule(b, a, bit)
	}
}

func (c *Code) drawFinderPattern(x, y int) {
	for dy := -4; dy <= 4; dy++ {
		for dx := -4; dx <= 4; dx++ {
			xx, yy := x+dx, y+dy
			if xx < 0 || yy < 0 || xx >= c.size || yy >= c.size {
				continue
			}
			d := dx
			if d < 0 {
				d = -d
			}
			ady := dy
			if ady < 0 {
				ady = -ady
			}
			if d < ady {
				d = ady // Chebyshev norm: the MAX of the two distances
			}
			c.setFunctionModule(xx, yy, d != 2 && d != 4)
		}
	}
}

func (c *Code) drawAlignmentPattern(x, y int) {
	for dy := -2; dy <= 2; dy++ {
		for dx := -2; dx <= 2; dx++ {
			adx, ady := dx, dy
			if adx < 0 {
				adx = -adx
			}
			if ady < 0 {
				ady = -ady
			}
			if adx < ady {
				adx = ady // Chebyshev norm: the MAX of the two distances
			}
			c.setFunctionModule(x+dx, y+dy, adx != 1)
		}
	}
}

func (c *Code) alignmentPatternPositions() []int {
	if c.version == 1 {
		return nil
	}
	numAlign := c.version/7 + 2
	step := (c.version*8 + numAlign*3 + 5) / (numAlign*4 - 4) * 2
	// Ascending like the reference: 6 first, then down-to-up positions.
	result := make([]int, 0, numAlign)
	result = append(result, 6)
	for i := numAlign - 2; i >= 0; i-- {
		result = append(result, c.size-7-i*step)
	}
	return result
}

// AlignmentCenters returns the (x, y) module coordinates of the alignment
// pattern centers, the three finder-corner overlaps excluded — for renderers
// that draw alignment patterns as explicit shapes rather than module grids.
func (c *Code) AlignmentCenters() [][2]int {
	pos := c.alignmentPatternPositions()
	n := len(pos)
	out := make([][2]int, 0, n*n)
	for i := 0; i < n; i++ {
		for j := 0; j < n; j++ {
			if (i == 0 && j == 0) || (i == 0 && j == n-1) || (i == n-1 && j == 0) {
				continue // skip the three finder corners
			}
			out = append(out, [2]int{pos[i], pos[j]})
		}
	}
	return out
}

func (c *Code) addECCAndInterleave(data []byte) []byte {
	version := c.version
	numBlocks := numECBlocksM[version]
	blockEccLen := eccCwPerBlockM[version]
	rawCodewords := numRawDataModules(version) / 8
	numShortBlocks := numBlocks - rawCodewords%numBlocks
	shortBlockLen := rawCodewords / numBlocks
	rsDiv := reedSolomonComputeDivisor(blockEccLen)
	blocks := make([][]byte, numBlocks)
	k := 0
	for i := 0; i < numBlocks; i++ {
		datLen := shortBlockLen - blockEccLen
		if i >= numShortBlocks {
			datLen++
		}
		dat := make([]byte, datLen)
		copy(dat, data[k:])
		k += datLen
		ecc := reedSolomonComputeRemainder(dat, rsDiv)
		if i < numShortBlocks {
			dat = append(dat, 0)
		}
		blocks[i] = append(dat, ecc...)
	}
	result := make([]byte, 0, rawCodewords)
	for i := 0; i < len(blocks[0]); i++ {
		for j, blk := range blocks {
			if i != shortBlockLen-blockEccLen || j >= numShortBlocks {
				result = append(result, blk[i])
			}
		}
	}
	return result
}

func (c *Code) drawCodewords(data []byte) {
	i := 0
	for right := c.size - 1; right > 0; right -= 2 {
		if right == 6 {
			right = 5 // skip the timing column; the pair becomes (5,4)
		}
		for vert := 0; vert < c.size; vert++ {
			for j := 0; j < 2; j++ {
				x := right - j
				upward := (right+1)&2 == 0
				y := c.size - 1 - vert
				if !upward {
					y = vert
				}
				if !c.isFunc[y][x] && i < len(data)*8 {
					c.modules[y][x] = data[i>>3]&(1<<(7-uint(i&7))) != 0
					i++
				}
			}
		}
	}
}

func (c *Code) applyMask(mask int) {
	for y := 0; y < c.size; y++ {
		for x := 0; x < c.size; x++ {
			if maskPattern(x, y, mask) == 0 && !c.isFunc[y][x] {
				c.modules[y][x] = !c.modules[y][x]
			}
		}
	}
}

func maskPattern(x, y, mask int) int {
	switch mask {
	case 0:
		return (x + y) % 2
	case 1:
		return y % 2
	case 2:
		return x % 3
	case 3:
		return (x + y) % 3
	case 4:
		return (x/3 + y/2) % 2
	case 5:
		return x*y%2 + x*y%3
	case 6:
		return (x*y%2 + x*y%3) % 2
	default:
		return ((x+y)%2 + x*y%3) % 2
	}
}

// Penalty constants (identical to the reference implementation).
const (
	penaltyN1 = 3
	penaltyN2 = 3
	penaltyN3 = 40
	penaltyN4 = 10
)

func (c *Code) penaltyScore() int {
	result := 0
	size := c.size
	// Adjacent same-color runs (rows, then columns) + finder-like patterns.
	for vert := 0; vert < 2; vert++ {
		for a := 0; a < size; a++ {
			runColor := false
			runLen := 0
			var history [7]int
			for b := 0; b < size; b++ {
				mod := c.modules[b][a]
				if vert == 0 {
					mod = c.modules[a][b]
				}
				if mod == runColor {
					runLen++
					if runLen == 5 {
						result += penaltyN1
					} else if runLen > 5 {
						result++
					}
				} else {
					// The previous run ended: record it, then count
					// finder-like patterns only after a LIGHT run.
					finderPenaltyAddHistory(runLen, &history, size)
					if !runColor {
						result += finderPenaltyCountPatterns(&history, size) * penaltyN3
					}
					runColor = mod
					runLen = 1
				}
			}
			result += finderPenaltyTerminateAndCount(runColor, runLen, &history, size) * penaltyN3
		}
	}
	// 2x2 blocks of the same color.
	for y := 0; y < size-1; y++ {
		for x := 0; x < size-1; x++ {
			if c.modules[y][x] == c.modules[y][x+1] && c.modules[y][x+1] == c.modules[y+1][x] && c.modules[y+1][x] == c.modules[y+1][x+1] {
				result += penaltyN2
			}
		}
	}
	// Dark/light balance.
	dark := 0
	for _, row := range c.modules {
		for _, m := range row {
			if m {
				dark++
			}
		}
	}
	total := size * size
	k := (abs(dark*20-total*10)+total-1)/total - 1
	result += k * penaltyN4
	return result
}

func finderPenaltyCountPatterns(history *[7]int, size int) int {
	n := history[1]
	if n == 0 {
		return 0
	}
	core := history[2] == n && history[4] == n && history[5] == n && history[3] == n*3
	count := 0
	if core && history[0] >= n*4 && history[6] >= n {
		count++
	}
	if core && history[6] >= n*4 && history[0] >= n {
		count++
	}
	return count
}

func finderPenaltyTerminateAndCount(currentRunColor bool, currentRunLength int, history *[7]int, size int) int {
	if currentRunColor {
		finderPenaltyAddHistory(currentRunLength, history, size)
		currentRunLength = 0
	}
	currentRunLength += size
	finderPenaltyAddHistory(currentRunLength, history, size)
	return finderPenaltyCountPatterns(history, size)
}

func finderPenaltyAddHistory(currentRunLength int, history *[7]int, size int) {
	if history[0] == 0 {
		currentRunLength += size
	}
	copy((*history)[1:], (*history)[:6])
	(*history)[0] = currentRunLength
}

func abs(x int) int {
	if x < 0 {
		return -x
	}
	return x
}

// Reed-Solomon over GF(2^8 / 0x11D), ported verbatim.
func reedSolomonComputeDivisor(degree int) []int {
	result := make([]int, degree)
	result[degree-1] = 1
	root := 1
	for i := 0; i < degree; i++ {
		for j := 0; j < degree; j++ {
			result[j] = reedSolomonMultiply(result[j], root)
			if j+1 < degree {
				result[j] ^= result[j+1]
			}
		}
		root = reedSolomonMultiply(root, 0x02)
	}
	return result
}

func reedSolomonComputeRemainder(data []byte, divisor []int) []byte {
	result := make([]byte, len(divisor))
	for _, b := range data {
		factor := int(b) ^ int(result[0])
		copy(result, result[1:])
		result[len(result)-1] = 0
		for i, coef := range divisor {
			result[i] = byte(int(result[i]) ^ reedSolomonMultiply(coef, factor))
		}
	}
	return result
}

func reedSolomonMultiply(x, y int) int {
	z := 0
	for i := 7; i >= 0; i-- {
		z = (z << 1) ^ ((z >> 7) * 0x11D)
		z ^= ((y >> uint(i)) & 1) * x
	}
	return z & 0xFF
}
