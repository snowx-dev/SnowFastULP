package ulpengine

import (
	"bufio"
	"io"
)

const (
	maxParsedLineLen = 4096
	// CRLF/LF framing around max record. parse() does the post-trim check.
	maxInputLineBytes = maxParsedLineLen + 2
)

// ReadBoundedLine is the exported seam for other packages (sflog's credential
// stream parser) that need the same bounded per-line read the ingest paths
// use: one \n-delimited record, no unbounded memory on a missing newline; a
// line over maxLen is drained to the delimiter and reported as tooLong
// instead of erroring, so a caller can skip it and keep reading.
func ReadBoundedLine(br *bufio.Reader, maxLen int) (line string, consumed int64, tooLong bool, err error) {
	return readBoundedLine(br, maxLen)
}

// one \n-delimited record, no unbounded mem on missing newlines.
// over maxLen, drain to delim and report tooLong
func readBoundedLine(br *bufio.Reader, maxLen int) (line string, consumed int64, tooLong bool, err error) {
	if maxLen < 0 {
		maxLen = 0
	}

	// fast path: whole line inside the bufio buffer -> view, no copy.
	// valid until the next read on br.
	if frag, rerr := br.ReadSlice('\n'); rerr != bufio.ErrBufferFull {
		n := int64(len(frag))
		switch {
		case rerr == io.EOF && n == 0:
			return "", 0, false, io.EOF
		case rerr != nil && rerr != io.EOF:
			return "", n, len(frag) > maxLen, rerr
		case len(frag) > maxLen:
			return "", n, true, nil
		}
		return unsafeString(frag), n, false, nil
	} else {
		return readBoundedLineSlow(br, maxLen, append([]byte(nil), frag...))
	}
}

func readBoundedLineSlow(br *bufio.Reader, maxLen int, out []byte) (line string, consumed int64, tooLong bool, err error) {
	consumed = int64(len(out))
	if len(out) > maxLen {
		tooLong, out = true, nil
	}
	for {
		frag, rerr := br.ReadSlice('\n')
		consumed += int64(len(frag))

		if !tooLong {
			if len(out)+len(frag) > maxLen {
				tooLong = true
				out = nil
			} else {
				out = append(out, frag...)
			}
		}

		switch rerr {
		case nil:
			if tooLong {
				return "", consumed, true, nil
			}
			return string(out), consumed, false, nil
		case bufio.ErrBufferFull:
			continue
		case io.EOF:
			if consumed == 0 {
				return "", 0, false, io.EOF
			}
			if tooLong {
				return "", consumed, true, nil
			}
			return string(out), consumed, false, nil
		default:
			return "", consumed, tooLong, rerr
		}
	}
}
