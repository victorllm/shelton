package backup

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"filippo.io/age"

	"shelton/internal/model"
)

const ageMagic = "age-encryption.org/v1"

func ageRecipients(value string) ([]age.Recipient, error) {
	value = strings.TrimSpace(value)
	if value == "" {
		return nil, model.NewError(model.CodeInvalidInput, "app.age", "recipient is empty")
	}
	if strings.HasPrefix(value, "age1") {
		recipient, err := age.ParseX25519Recipient(value)
		if err != nil {
			return nil, model.WrapError(model.CodeInvalidInput, "app.age", err)
		}
		return []age.Recipient{recipient}, nil
	}
	file, err := os.Open(value)
	if err != nil {
		return nil, model.WrapError(model.CodeInvalidInput, "app.age", err)
	}
	defer func() { _ = file.Close() }()
	recipients, err := age.ParseRecipients(file)
	if err != nil {
		return nil, model.WrapError(model.CodeInvalidInput, "app.age", err)
	}
	if len(recipients) == 0 {
		return nil, model.NewError(model.CodeInvalidInput, "app.age", "recipient file is empty")
	}
	return recipients, nil
}

func ageIdentities(path string) ([]age.Identity, error) {
	path = strings.TrimSpace(path)
	if path == "" {
		return nil, model.NewError(model.CodeInvalidInput, "app.age", "identity file is required")
	}
	if info, err := os.Stat(path); err != nil {
		return nil, model.WrapError(model.CodeInvalidInput, "app.age", err)
	} else if runtime.GOOS != "windows" && info.Mode().Perm()&0o077 != 0 {
		return nil, model.NewError(model.CodeSecurity, "app.age", "identity file permissions must be 0600")
	}
	file, err := os.Open(path)
	if err != nil {
		return nil, model.WrapError(model.CodeInvalidInput, "app.age", err)
	}
	defer func() { _ = file.Close() }()
	identities, err := age.ParseIdentities(file)
	if err != nil {
		return nil, model.WrapError(model.CodeInvalidInput, "app.age", err)
	}
	if len(identities) == 0 {
		return nil, model.NewError(model.CodeInvalidInput, "app.age", "identity file is empty")
	}
	return identities, nil
}

func IsAgeEncrypted(path string) (bool, error) {
	file, err := os.Open(path)
	if err != nil {
		return false, err
	}
	defer func() { _ = file.Close() }()
	header := make([]byte, len(ageMagic))
	n, err := io.ReadFull(file, header)
	if err != nil && err != io.ErrUnexpectedEOF && err != io.EOF {
		return false, err
	}
	return string(header[:n]) == ageMagic, nil
}

func encryptAgeFile(src, dst, recipient string) error {
	recipients, err := ageRecipients(recipient)
	if err != nil {
		return err
	}
	in, err := os.Open(src)
	if err != nil {
		return model.WrapError(model.CodeStore, "app.age", err)
	}
	defer func() { _ = in.Close() }()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return model.WrapError(model.CodeStore, "app.age", err)
	}
	writer, err := age.Encrypt(out, recipients...)
	if err != nil {
		_ = out.Close()
		return model.WrapError(model.CodeInternal, "app.age", err)
	}
	_, copyErr := io.Copy(writer, in)
	closeWriterErr := writer.Close()
	closeErr := out.Close()
	if copyErr != nil {
		return model.WrapError(model.CodeStore, "app.age", copyErr)
	}
	if closeWriterErr != nil {
		return model.WrapError(model.CodeStore, "app.age", closeWriterErr)
	}
	return closeErr
}

func decryptAgeFile(src, dst, identity string) error {
	identities, err := ageIdentities(identity)
	if err != nil {
		return err
	}
	in, err := os.Open(src)
	if err != nil {
		return model.WrapError(model.CodeStore, "app.age", err)
	}
	defer func() { _ = in.Close() }()
	reader, err := age.Decrypt(in, identities...)
	if err != nil {
		return model.WrapError(model.CodeInvalidInput, "app.age", err)
	}
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return model.WrapError(model.CodeStore, "app.age", err)
	}
	_, copyErr := io.Copy(out, reader)
	closeErr := out.Close()
	if copyErr != nil {
		return model.WrapError(model.CodeStore, "app.age", copyErr)
	}
	return closeErr
}

// GenerateAgeIdentity writes a new X25519 identity (0600) and returns its
// recipient. Existing files are refused.
func GenerateAgeIdentity(path string) (string, error) {
	if strings.TrimSpace(path) == "" {
		return "", model.NewError(model.CodeInvalidInput, "app.age", "identity path is empty")
	}
	identity, err := age.GenerateX25519Identity()
	if err != nil {
		return "", model.WrapError(model.CodeInternal, "app.age", err)
	}
	if info, err := os.Lstat(path); err == nil {
		_ = info
		return "", model.NewError(model.CodeInvalidInput, "app.age", "identity file already exists")
	} else if !os.IsNotExist(err) {
		return "", model.WrapError(model.CodeStore, "app.age", err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return "", model.WrapError(model.CodeStore, "app.age", err)
	}
	file, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return "", model.WrapError(model.CodeStore, "app.age", err)
	}
	if _, err := fmt.Fprintf(file, "# created: %s\n%s\n", "shelton age identity", identity.String()); err != nil {
		_ = file.Close()
		_ = os.Remove(path)
		return "", model.WrapError(model.CodeStore, "app.age", err)
	}
	if err := file.Close(); err != nil {
		return "", model.WrapError(model.CodeStore, "app.age", err)
	}
	return identity.Recipient().String(), nil
}
