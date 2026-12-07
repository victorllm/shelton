package attachment

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"strings"

	pdf "github.com/ledongthuc/pdf"

	"shelton/internal/model"
)

const maxPDFPages = 200

// extractPDFText returns bounded plain text from a PDF's text layer. It does
// not OCR; image-only PDFs yield an explicit error instead of empty content.
func extractPDFText(ctx context.Context, data []byte, maxBytes int64) (text string, err error) {
	defer func() {
		if value := recover(); value != nil {
			text = ""
			err = model.NewError(model.CodeInvalidInput, "attachment.pdf",
				fmt.Sprintf("malformed PDF: %v", value))
		}
	}()
	if ctx == nil {
		return "", model.NewError(model.CodeInvalidInput, "attachment.pdf", "context is nil")
	}
	if maxBytes <= 0 {
		maxBytes = 1 << 20
	}
	if err := ctx.Err(); err != nil {
		return "", model.WrapError(model.CodeCanceled, "attachment.pdf", err)
	}
	reader, err := safePDFReader(data)
	if err != nil {
		return "", err
	}
	if pages := reader.NumPage(); pages <= 0 || pages > maxPDFPages {
		return "", model.NewError(model.CodeInvalidInput, "attachment.pdf",
			fmt.Sprintf("PDF page count %d is outside the supported range", pages))
	}
	plain, err := reader.GetPlainText()
	if err != nil {
		return "", model.WrapError(model.CodeInvalidInput, "attachment.pdf", err)
	}
	bounded, err := io.ReadAll(io.LimitReader(plain, maxBytes+1))
	if err != nil {
		return "", model.WrapError(model.CodeInternal, "attachment.pdf", err)
	}
	if int64(len(bounded)) > maxBytes {
		return "", model.NewError(model.CodeInvalidInput, "attachment.pdf", "PDF text exceeds the size limit")
	}
	text = strings.ToValidUTF8(string(bounded), "�")
	text = strings.TrimSpace(text)
	if text == "" {
		return "", model.NewError(model.CodeInvalidInput, "attachment.pdf",
			"PDF has no extractable text (scanned PDFs require OCR, which is not supported)")
	}
	return text, nil
}

func safePDFReader(data []byte) (reader *pdf.Reader, err error) {
	defer func() {
		if value := recover(); value != nil {
			reader = nil
			err = model.NewError(model.CodeInvalidInput, "attachment.pdf",
				fmt.Sprintf("malformed PDF: %v", value))
		}
	}()
	reader, err = pdf.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return nil, model.WrapError(model.CodeInvalidInput, "attachment.pdf", err)
	}
	return reader, nil
}
