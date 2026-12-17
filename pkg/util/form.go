// SPDX-FileCopyrightText: © 2026 DSLab - Fondazione Bruno Kessler
//
// SPDX-License-Identifier: Apache-2.0

package util

import (
	"bytes"
	"errors"
	"fmt"
	"mime/multipart"
	"net/textproto"
	"strings"
)

// FormPart is a field of a multipart/form-data body: a text value, or a
// file when File is not nil.
type FormPart struct {
	Name string
	Text string
	// File is the content of a file; Filename and ContentType describe it.
	File        []byte
	Filename    string
	ContentType string
}

// IsFile reports whether the part is a file.
func (p FormPart) IsFile() bool { return p.File != nil }

var quoteEscaper = strings.NewReplacer(`\`, `\\`, `"`, `\"`)

// EncodeMultipartForm encodes parts, in order, as a multipart/form-data body,
// and returns it with its content type (which carries the boundary). A file
// without a content type is sent as application/octet-stream.
func EncodeMultipartForm(parts []FormPart) (body []byte, contentType string, err error) {
	var buf bytes.Buffer
	writer := multipart.NewWriter(&buf)
	for _, part := range parts {
		if part.Name == "" {
			return nil, "", errors.New("a form field has no name")
		}
		header := textproto.MIMEHeader{}
		disposition := fmt.Sprintf(`form-data; name="%s"`, quoteEscaper.Replace(part.Name))
		content := []byte(part.Text)
		if part.IsFile() {
			filename := part.Filename
			if filename == "" {
				filename = part.Name
			}
			disposition += fmt.Sprintf(`; filename="%s"`, quoteEscaper.Replace(filename))
			fileType := part.ContentType
			if fileType == "" {
				fileType = "application/octet-stream"
			}
			header.Set("Content-Type", fileType)
			content = part.File
		}
		header.Set("Content-Disposition", disposition)
		w, err := writer.CreatePart(header)
		if err != nil {
			return nil, "", err
		}
		if _, err := w.Write(content); err != nil {
			return nil, "", err
		}
	}
	if err := writer.Close(); err != nil {
		return nil, "", err
	}
	return buf.Bytes(), writer.FormDataContentType(), nil
}
