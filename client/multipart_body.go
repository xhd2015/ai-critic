package client

import (
	"bytes"
	"fmt"
	"io"
	"mime/multipart"
	"os"
)

// multipartBody accumulates a multipart/form-data request body: small JSON parts
// and one file part, the shape the install endpoint reads.
type multipartBody struct {
	buf  bytes.Buffer
	form *multipart.Writer
}

func newMultipartBody() *multipartBody {
	b := &multipartBody{}
	b.form = multipart.NewWriter(&b.buf)
	return b
}

func (b *multipartBody) contentType() string { return b.form.FormDataContentType() }

func (b *multipartBody) reader() io.Reader {
	_ = b.form.Close()
	return bytes.NewReader(b.buf.Bytes())
}

// addField writes one plain form field.
func (b *multipartBody) addField(name, value string) {
	_ = b.form.WriteField(name, value)
}

// addFile writes one file part, streaming it from disk.
func (b *multipartBody) addFile(name, path string) error {
	f, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("open %s: %w", path, err)
	}
	defer f.Close()
	part, err := b.form.CreateFormFile(name, path)
	if err != nil {
		return err
	}
	if _, err := io.Copy(part, f); err != nil {
		return fmt.Errorf("copy %s: %w", path, err)
	}
	return nil
}
