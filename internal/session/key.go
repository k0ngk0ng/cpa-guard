package session

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
)

func archiveCipher(secret string) (cipher.AEAD, error) {
	if len(secret) < 32 {
		return nil, errors.New("sessions encryption key must contain at least 32 bytes")
	}
	sum := sha256.Sum256([]byte("cpa-guard/session/v1\x00" + secret))
	block, err := aes.NewCipher(sum[:])
	if err != nil {
		return nil, err
	}
	return cipher.NewGCMWithRandomNonce(block)
}

func localCipher(root *os.Root, path string) (cipher.AEAD, error) {
	secret, err := readLocalKey(path)
	if err == nil {
		return archiveCipher(secret)
	}
	if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	dir, err := root.Open("archives")
	if err != nil {
		return nil, err
	}
	_, err = dir.ReadDir(1)
	dir.Close()
	if err == nil {
		return archiveCipher(os.Getenv("GUARD_SESSION_KEY"))
	}
	if err != io.EOF {
		return nil, err
	}
	if err := createLocalKey(path); err != nil && !errors.Is(err, os.ErrExist) {
		return nil, err
	}
	secret, err = readLocalKey(path)
	if err != nil {
		return nil, err
	}
	return archiveCipher(secret)
}

func readLocalKey(path string) (string, error) {
	stat, err := os.Lstat(path)
	if err != nil {
		return "", err
	}
	if !stat.Mode().IsRegular() || stat.Mode().Perm()&0077 != 0 || stat.Size() > 65 {
		return "", errors.New("invalid or unprotected local session key")
	}
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	actual, err := f.Stat()
	if err != nil {
		return "", err
	}
	if !os.SameFile(stat, actual) {
		return "", errors.New("local session key changed during open")
	}
	b, err := io.ReadAll(io.LimitReader(f, 66))
	if err != nil {
		return "", err
	}
	secret := strings.TrimSuffix(string(b), "\n")
	if !validHash(secret) {
		return "", errors.New("invalid local session key")
	}
	return secret, nil
}

func createLocalKey(path string) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	file, err := os.CreateTemp(dir, ".sessions-key-*")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	var key [32]byte
	rand.Read(key[:])
	if _, err = file.WriteString(hex.EncodeToString(key[:]) + "\n"); err == nil {
		err = file.Sync()
	}
	closeErr := file.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	return os.Link(file.Name(), path)
}
