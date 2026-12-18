package organizationrules

import (
	"bytes"
	"errors"
	"io"
)

type boundedOutput struct {
	bytes.Buffer
	limit int
}

func (b *boundedOutput) Write(data []byte) (int, error) {
	if b.Len()+len(data) > b.limit {
		return 0, errors.New("agent output exceeds limit")
	}
	return b.Buffer.Write(data)
}

// bytes.Buffer's promoted ReadFrom would let io.Copy bypass Write's limit.
func (b *boundedOutput) ReadFrom(reader io.Reader) (int64, error) {
	return io.Copy(struct{ io.Writer }{b}, reader)
}
