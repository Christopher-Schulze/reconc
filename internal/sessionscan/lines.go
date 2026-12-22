package sessionscan

import (
	"bufio"
	"bytes"
	"errors"
	"io"
)

// maxLineBytes bounds one record. Larger ones hold images or copied files.
const maxLineBytes = 8 << 20

// eachLine calls use for every line. A line beyond the limit is passed as nil,
// so the reader can count it without holding it. The slice is valid only during
// the call.
func eachLine(source io.Reader, use func([]byte)) error {
	reader := bufio.NewReaderSize(source, 256<<10)
	var long []byte
	tooLong := false
	for {
		part, err := reader.ReadSlice('\n')
		if errors.Is(err, bufio.ErrBufferFull) {
			if tooLong = tooLong || len(long)+len(part) > maxLineBytes; tooLong {
				long = long[:0]
			} else {
				long = append(long, part...)
			}
			continue
		}
		if err != nil && !errors.Is(err, io.EOF) {
			return err
		}
		switch {
		case tooLong || len(long)+len(part) > maxLineBytes:
			use(nil)
		case len(long) > 0:
			use(bytes.TrimSpace(append(long, part...)))
		case len(bytes.TrimSpace(part)) > 0:
			use(bytes.TrimSpace(part))
		}
		long, tooLong = long[:0], false
		if err != nil {
			return nil
		}
	}
}
