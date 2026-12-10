package cliproxy

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"

	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
)

func provimuxAffinityMAC(secret []byte, label string) []byte {
	mac := hmac.New(sha256.New, secret)
	mac.Write([]byte(label))
	return mac.Sum(nil)
}

func provimuxAffinityKeyCheckValue(secret []byte) []byte {
	return provimuxAffinityMAC(secret, "provimux affinity key check v2")[:provimuxAffinityKeyCheck]
}

// provimuxAffinityKeyBytes is the key file's content for secret.
func provimuxAffinityKeyBytes(secret []byte) []byte {
	out := append([]byte(provimuxAffinityKeyMagic), secret...)
	return append(out, provimuxAffinityKeyCheckValue(secret)...)
}

// provimuxAffinityReadKey reads the key without creating it: (nil, "", nil) when absent. It is
// used only when it is ours (format, length, check value) and a regular file owned by the running
// user with no group or other access; a key of ours with a wider mode is set to 0600 (note).
func provimuxAffinityReadKey(path string) (secret []byte, note string, err error) {
	info, errStat := os.Lstat(path)
	if errStat != nil {
		if errors.Is(errStat, fs.ErrNotExist) {
			return nil, "", nil
		}
		return nil, "", &provimuxAffinityBlocked{provimuxReasonPathUnusable, errStat.Error()}
	}
	if !info.Mode().IsRegular() {
		return nil, "", provimuxAffinityNotOurs(path, "key")
	}
	data, errRead := os.ReadFile(path)
	if errRead != nil {
		return nil, "", &provimuxAffinityBlocked{provimuxReasonPathUnusable, errRead.Error()}
	}
	size := len(provimuxAffinityKeyMagic) + provimuxAffinityKeySize + provimuxAffinityKeyCheck
	if len(data) != size || !bytes.HasPrefix(data, []byte(provimuxAffinityKeyMagic)) {
		return nil, "", provimuxAffinityNotOurs(path, "key")
	}
	secret = data[len(provimuxAffinityKeyMagic) : len(provimuxAffinityKeyMagic)+provimuxAffinityKeySize]
	if !hmac.Equal(data[len(data)-provimuxAffinityKeyCheck:], provimuxAffinityKeyCheckValue(secret)) {
		return nil, "", provimuxAffinityNotOurs(path, "key")
	}
	if !provimuxAffinityOwnedByUs(info) {
		return nil, "", &provimuxAffinityBlocked{provimuxReasonKeyPrivate, path + " belongs to another user"}
	}
	if provimuxAffinityUnixModes && info.Mode().Perm()&0o077 != 0 {
		if errChmod := os.Chmod(path, 0o600); errChmod != nil {
			return nil, "", &provimuxAffinityBlocked{provimuxReasonKeyPrivate, fmt.Sprintf("%s is %04o and cannot be made 0600: %v", path, info.Mode().Perm(), errChmod)}
		}
		note = fmt.Sprintf("%s was %04o; set to 0600", path, info.Mode().Perm())
	}
	return secret, note, nil
}

// provimuxAffinityMakeKey creates the key (it must not exist).
func provimuxAffinityMakeKey(path string) ([]byte, error) {
	secret := make([]byte, provimuxAffinityKeySize)
	if _, errRand := rand.Read(secret); errRand != nil {
		return nil, errRand
	}
	file, errCreate := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if errCreate != nil {
		return nil, errCreate
	}
	_, errWrite := file.Write(provimuxAffinityKeyBytes(secret))
	errSync := file.Sync()
	errClose := file.Close()
	if errWrite != nil || errSync != nil || errClose != nil {
		// The file is the one this call created, still unused.
		_ = os.Remove(path)
		return nil, errors.Join(errWrite, errSync, errClose)
	}
	return secret, nil
}

func provimuxAffinityAEAD(secret []byte) (cipher.AEAD, error) {
	block, errBlock := aes.NewCipher(provimuxAffinityMAC(secret, "provimux affinity snapshot v2"))
	if errBlock != nil {
		return nil, errBlock
	}
	return cipher.NewGCM(block)
}

func provimuxAffinitySeal(secret []byte, state *coreauth.ProvimuxAffinityState) ([]byte, error) {
	plain, errMarshal := json.Marshal(state)
	if errMarshal != nil {
		return nil, errMarshal
	}
	aead, errAEAD := provimuxAffinityAEAD(secret)
	if errAEAD != nil {
		return nil, errAEAD
	}
	nonce := make([]byte, aead.NonceSize())
	if _, errRand := rand.Read(nonce); errRand != nil {
		return nil, errRand
	}
	out := append([]byte(provimuxAffinityMagic), nonce...)
	return aead.Seal(out, nonce, plain, []byte(provimuxAffinityMagic)), nil
}

func provimuxAffinityUnseal(secret, data []byte) ([]byte, error) {
	if len(secret) != provimuxAffinityKeySize {
		return nil, errors.New("no key")
	}
	aead, errAEAD := provimuxAffinityAEAD(secret)
	if errAEAD != nil {
		return nil, errAEAD
	}
	if !bytes.HasPrefix(data, []byte(provimuxAffinityMagic)) || len(data) < len(provimuxAffinityMagic)+aead.NonceSize() {
		return nil, errors.New("not a Provimux session-affinity snapshot")
	}
	body := data[len(provimuxAffinityMagic):]
	plain, errOpen := aead.Open(nil, body[:aead.NonceSize()], body[aead.NonceSize():], []byte(provimuxAffinityMagic))
	if errOpen != nil {
		return nil, errors.New("snapshot does not authenticate with this installation's key")
	}
	return plain, nil
}

func provimuxAffinityOpen(secret, data []byte) (*coreauth.ProvimuxAffinityState, error) {
	plain, errUnseal := provimuxAffinityUnseal(secret, data)
	if errUnseal != nil {
		return nil, errUnseal
	}
	var state coreauth.ProvimuxAffinityState
	if errDecode := json.Unmarshal(plain, &state); errDecode != nil {
		return nil, errDecode
	}
	return &state, nil
}

// provimuxAffinityAuthenticates reports whether path holds a regular file that authenticates
// under secret: (present, ours). An unreadable file is present and not ours.
func provimuxAffinityAuthenticates(path string, secret []byte) (present, ours bool, info fs.FileInfo) {
	info, errStat := os.Lstat(path)
	if errStat != nil {
		return !errors.Is(errStat, fs.ErrNotExist), false, nil
	}
	if !info.Mode().IsRegular() {
		return true, false, info
	}
	data, errRead := os.ReadFile(path)
	if errRead != nil {
		return true, false, info
	}
	_, errUnseal := provimuxAffinityUnseal(secret, data)
	return true, errUnseal == nil, info
}

// provimuxAffinityAccount names an account on disk: an HMAC of its stable identity.
func provimuxAffinityAccount(secret []byte, identity string) string {
	return hex.EncodeToString(provimuxAffinityMAC(secret, "provimux affinity account\x00"+identity)[:16])
}

// provimuxAffinityScopeToken names a caller scope on disk: an HMAC of it under the snapshot's key.
// Since 8.1.10 upstream keeps a binding per caller scope (an unsalted hash of the client key); the
// file holds only this token.
func provimuxAffinityScopeToken(secret []byte, scope string) string {
	return hex.EncodeToString(provimuxAffinityMAC(secret, "provimux affinity scope\x00"+scope)[:16])
}
