package attachment

import (
	"bytes"
	"context"
	"fmt"
	"testing"

	"shelton/internal/model"
)

func minimalPDF(text string) []byte {
	var body bytes.Buffer
	body.WriteString("%PDF-1.4\n")
	offsets := make([]int, 6)
	add := func(index int, value string) {
		offsets[index] = body.Len()
		fmt.Fprintf(&body, "%d 0 obj\n%s\nendobj\n", index, value)
	}
	add(1, "<< /Type /Catalog /Pages 2 0 R >>")
	add(2, "<< /Type /Pages /Kids [3 0 R] /Count 1 >>")
	add(3, "<< /Type /Page /Parent 2 0 R /MediaBox [0 0 612 792] /Resources << /Font << /F1 4 0 R >> >> /Contents 5 0 R >>")
	add(4, "<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica >>")
	stream := fmt.Sprintf("BT /F1 12 Tf 72 720 Td (%s) Tj ET", text)
	offsets[5] = body.Len()
	fmt.Fprintf(&body, "5 0 obj\n<< /Length %d >>\nstream\n%s\nendstream\nendobj\n", len(stream), stream)
	xref := body.Len()
	fmt.Fprintf(&body, "xref\n0 6\n0000000000 65535 f \n")
	for i := 1; i <= 5; i++ {
		fmt.Fprintf(&body, "%010d 00000 n \n", offsets[i])
	}
	fmt.Fprintf(&body, "trailer\n<< /Size 6 /Root 1 0 R >>\nstartxref\n%d\n%%%%EOF\n", xref)
	return body.Bytes()
}

func TestStoreExtractsPDFText(t *testing.T) {
	store, err := NewStore(t.TempDir(), Limits{MaxFileBytes: 1 << 20, MaxImageBytes: 1 << 20})
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	part, err := store.ImportBytes(context.Background(), minimalPDF("Hello PDF"), "sample.pdf", "application/pdf", "cli")
	if err != nil {
		t.Fatalf("ImportBytes PDF: %v", err)
	}
	if part.Type != model.ContentFile || part.MIMEType != "text/plain" {
		t.Fatalf("part = %+v", part)
	}
	resolved, err := store.Resolve(context.Background(), part.Ref)
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if !bytes.Contains(resolved.Data, []byte("Hello PDF")) {
		t.Fatalf("extracted text = %q", resolved.Data)
	}
	if _, err := store.ImportBytes(context.Background(), minimalPDF(""), "empty.pdf", "application/pdf", "cli"); err == nil {
		t.Fatal("empty/scanned PDF import succeeded, want explicit extraction error")
	}
}
