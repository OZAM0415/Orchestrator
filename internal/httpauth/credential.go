package httpauth

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
)

const maxTokenFileBytes = 16 << 10

// Preserve filesystem causes for errors.Is/As without logging the path.
type tokenFileError struct{ cause error }

func (e *tokenFileError) Error() string { return "failed to read token file" }
func (e *tokenFileError) Unwrap() error { return e.cause }

// ReadTokenFile loads one bearer token from a trusted directory at startup.
func ReadTokenFile(path string) (string, error) {
	if !filepath.IsAbs(path) {
		return "", errors.New("token file path must be absolute")
	}
	data, err := readFile(path)
	if err != nil {
		return "", &tokenFileError{err}
	}
	if len(data) > maxTokenFileBytes {
		return "", errors.New("token file exceeds 16 KiB")
	}
	token := string(data)
	if line, ok := strings.CutSuffix(token, "\n"); ok {
		token = strings.TrimSuffix(line, "\r")
	}
	if !ValidBearerToken(token) {
		return "", errors.New("invalid bearer token in file")
	}
	return token, nil
}

func readFile(path string) (data []byte, err error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, errors.New("token file must be a regular file")
	}
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() {
		err = errors.Join(err, file.Close())
	}()
	opened, err := file.Stat()
	if err != nil {
		return nil, err
	}
	if !opened.Mode().IsRegular() || !os.SameFile(info, opened) {
		return nil, errors.New("token file changed during open")
	}
	return io.ReadAll(io.LimitReader(file, maxTokenFileBytes+1))
}
