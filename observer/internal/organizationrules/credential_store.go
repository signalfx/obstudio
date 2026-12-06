package organizationrules

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"

	"github.com/zalando/go-keyring"
)

// Keep each entry below the macOS command buffer and Windows credential limit.
// A small manifest is switched only after every new part has been stored.
const credentialPartSize = 1600
const credentialPartsPrefix = "\x00obstudio-credential-parts-v1:"

type systemCredentialStore struct{}
type rawSystemCredentialStore struct{}

var systemCredentialLocks sync.Map

func systemCredentialLock(service, account string) *sync.RWMutex {
	lock, _ := systemCredentialLocks.LoadOrStore(service+"\x00"+account, &sync.RWMutex{})
	return lock.(*sync.RWMutex)
}

func (rawSystemCredentialStore) Get(s, a string) (string, error) { return keyring.Get(s, a) }
func (rawSystemCredentialStore) Set(s, a, v string) error        { return keyring.Set(s, a, v) }
func (rawSystemCredentialStore) Delete(s, a string) error        { return keyring.Delete(s, a) }
func (systemCredentialStore) Get(s, a string) (string, error) {
	lock := systemCredentialLock(s, a)
	lock.RLock()
	defer lock.RUnlock()
	return (splitCredentialStore{rawSystemCredentialStore{}}).Get(s, a)
}
func (systemCredentialStore) Set(s, a, v string) error {
	lock := systemCredentialLock(s, a)
	lock.Lock()
	defer lock.Unlock()
	return (splitCredentialStore{rawSystemCredentialStore{}}).Set(s, a, v)
}
func (systemCredentialStore) Delete(s, a string) error {
	lock := systemCredentialLock(s, a)
	lock.Lock()
	defer lock.Unlock()
	return (splitCredentialStore{rawSystemCredentialStore{}}).Delete(s, a)
}

type splitCredentialStore struct{ base CredentialStore }
type credentialParts struct {
	Generation string `json:"generation"`
	Count      int    `json:"count"`
	Bytes      int    `json:"bytes"`
}

func parseCredentialParts(value string) (credentialParts, bool, error) {
	var parts credentialParts
	if !strings.HasPrefix(value, credentialPartsPrefix) {
		return parts, false, nil
	}
	err := json.Unmarshal([]byte(strings.TrimPrefix(value, credentialPartsPrefix)), &parts)
	if err != nil || !connectionIDPattern.MatchString(parts.Generation) || parts.Count < 1 || parts.Count > 128 || parts.Bytes < 1 || parts.Bytes > 128<<10 {
		return parts, true, errors.New("credential entry is incomplete; reconnect")
	}
	return parts, true, nil
}

func credentialPartAccount(account string, parts credentialParts, index int) string {
	return fmt.Sprintf("%s.parts.%s.%d", account, parts.Generation, index)
}

func (s splitCredentialStore) Get(service, account string) (string, error) {
	value, err := s.base.Get(service, account)
	if err != nil {
		return "", err
	}
	parts, split, err := parseCredentialParts(value)
	if err != nil || !split {
		return value, err
	}
	var encoded strings.Builder
	for index := 0; index < parts.Count; index++ {
		part, err := s.base.Get(service, credentialPartAccount(account, parts, index))
		if err != nil || len(part) > credentialPartSize {
			return "", errors.New("credential entry is incomplete; reconnect")
		}
		encoded.WriteString(part)
	}
	decoded, err := base64.StdEncoding.DecodeString(encoded.String())
	if err != nil || len(decoded) != parts.Bytes {
		return "", errors.New("credential entry is incomplete; reconnect")
	}
	return string(decoded), nil
}

func (s splitCredentialStore) clear(service, account string, parts credentialParts) {
	for index := 0; index < parts.Count; index++ {
		_ = s.base.Delete(service, credentialPartAccount(account, parts, index))
	}
}

func (s splitCredentialStore) Set(service, account, value string) error {
	if len(value) > 128<<10 {
		return errors.New("credential exceeds the supported size")
	}
	previous, err := s.base.Get(service, account)
	if err != nil && !errors.Is(err, keyring.ErrNotFound) {
		return err
	}
	old, split, err := parseCredentialParts(previous)
	if err != nil {
		split = false
	}
	if len(value) <= credentialPartSize {
		if err := s.base.Set(service, account, value); err != nil {
			return err
		}
		if split {
			s.clear(service, account, old)
		}
		return nil
	}
	generation, err := documentID()
	if err != nil {
		return err
	}
	encoded := base64.StdEncoding.EncodeToString([]byte(value))
	parts := credentialParts{Generation: generation, Count: (len(encoded) + credentialPartSize - 1) / credentialPartSize, Bytes: len(value)}
	for index := 0; index < parts.Count; index++ {
		part := encoded[index*credentialPartSize : min((index+1)*credentialPartSize, len(encoded))]
		if err := s.base.Set(service, credentialPartAccount(account, parts, index), part); err != nil {
			s.clear(service, account, parts)
			return err
		}
	}
	raw, _ := json.Marshal(parts)
	if err := s.base.Set(service, account, credentialPartsPrefix+string(raw)); err != nil {
		s.clear(service, account, parts)
		return err
	}
	if split {
		s.clear(service, account, old)
	}
	return nil
}

func (s splitCredentialStore) Delete(service, account string) error {
	value, err := s.base.Get(service, account)
	if err != nil {
		return err
	}
	parts, split, parseErr := parseCredentialParts(value)
	if err := s.base.Delete(service, account); err != nil {
		return err
	}
	if split && parseErr == nil {
		s.clear(service, account, parts)
	}
	return nil
}
