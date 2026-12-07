package organizationrules

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/zalando/go-keyring"

	"github.com/signalfx/obstudio/observer/internal/credentials"
)

// Keep each entry below the macOS command buffer and Windows credential limit.
// A small manifest is switched only after every new part has been stored.
const credentialPartSize = 1600
const credentialPartsPrefix = "\x00obstudio-credential-parts-v1:"

type systemCredentialStore struct{ backend credentials.Backend }
type rawSystemCredentialStore struct{}

type credentialStoreBackend struct{ store CredentialStore }

var sharedOrganizationCredentials = credentials.NewSharedBackend(credentialStoreBackend{splitCredentialStore{rawSystemCredentialStore{}}})

func (rawSystemCredentialStore) Get(s, a string) (string, error) { return keyring.Get(s, a) }
func (rawSystemCredentialStore) Set(s, a, v string) error        { return keyring.Set(s, a, v) }
func (rawSystemCredentialStore) Delete(s, a string) error        { return keyring.Delete(s, a) }

func (s credentialStoreBackend) Get(key string) (string, error) {
	service, account, _ := strings.Cut(key, "\x00")
	return s.store.Get(service, account)
}
func (s credentialStoreBackend) Set(key, value string) error {
	service, account, _ := strings.Cut(key, "\x00")
	return s.store.Set(service, account, value)
}
func (s credentialStoreBackend) Delete(key string) error {
	service, account, _ := strings.Cut(key, "\x00")
	return s.store.Delete(service, account)
}
func (s systemCredentialStore) storage() credentials.Backend {
	if s.backend != nil {
		return s.backend
	}
	return sharedOrganizationCredentials
}
func (s systemCredentialStore) Get(service, account string) (string, error) {
	return s.storage().Get(service + "\x00" + account)
}
func (s systemCredentialStore) Set(service, account, value string) error {
	return s.storage().Set(service+"\x00"+account, value)
}
func (s systemCredentialStore) Delete(service, account string) error {
	return s.storage().Delete(service + "\x00" + account)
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

func (s splitCredentialStore) clear(service, account string, parts credentialParts) error {
	var failures []error
	for index := 0; index < parts.Count; index++ {
		if err := s.base.Delete(service, credentialPartAccount(account, parts, index)); err != nil && !errors.Is(err, keyring.ErrNotFound) {
			failures = append(failures, err)
		}
	}
	return errors.Join(failures...)
}

func credentialCleanupAccount(account string) string { return account + ".parts.cleanup-v1" }

func (s splitCredentialStore) pending(service, account string) ([]credentialParts, error) {
	value, err := s.base.Get(service, credentialCleanupAccount(account))
	if errors.Is(err, keyring.ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var pending []credentialParts
	if len(value) > credentialPartSize || json.Unmarshal([]byte(value), &pending) != nil {
		return nil, errors.New("credential cleanup record is invalid")
	}
	for _, parts := range pending {
		raw, _ := json.Marshal(parts)
		if _, _, err := parseCredentialParts(credentialPartsPrefix + string(raw)); err != nil {
			return nil, err
		}
	}
	return pending, nil
}

func (s splitCredentialStore) savePending(service, account string, pending []credentialParts) error {
	if len(pending) == 0 {
		err := s.base.Delete(service, credentialCleanupAccount(account))
		if errors.Is(err, keyring.ErrNotFound) {
			return nil
		}
		return err
	}
	raw, err := json.Marshal(pending)
	if err != nil || len(raw) > credentialPartSize {
		return errors.New("credential cleanup is pending; disconnect and retry")
	}
	return s.base.Set(service, credentialCleanupAccount(account), string(raw))
}

// The journal contains generation identifiers, never credential values. Leave it
// intact when cleanup or its checkpoint fails so disconnect can retry safely.
func (s splitCredentialStore) cleanPending(service, account, active string, pending []credentialParts) error {
	var remaining []credentialParts
	var failures []error
	for _, parts := range pending {
		if parts.Generation == active {
			continue
		}
		if err := s.clear(service, account, parts); err != nil {
			remaining = append(remaining, parts)
			failures = append(failures, err)
		}
	}
	failures = append(failures, s.savePending(service, account, remaining))
	return errors.Join(failures...)
}

func appendCredentialGeneration(pending []credentialParts, parts credentialParts) []credentialParts {
	for _, existing := range pending {
		if existing.Generation == parts.Generation {
			return pending
		}
	}
	return append(pending, parts)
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
	if err != nil || !split {
		old = credentialParts{}
	}
	pending, err := s.pending(service, account)
	if err != nil {
		return err
	}
	if len(pending) != 0 {
		_ = s.cleanPending(service, account, old.Generation, pending)
		pending, err = s.pending(service, account)
		if err != nil {
			return err
		}
	}
	if old.Generation != "" {
		pending = appendCredentialGeneration(pending, old)
	}
	var parts credentialParts
	encoded := ""
	if len(value) > credentialPartSize {
		generation, err := documentID()
		if err != nil {
			return err
		}
		encoded = base64.StdEncoding.EncodeToString([]byte(value))
		parts = credentialParts{Generation: generation, Count: (len(encoded) + credentialPartSize - 1) / credentialPartSize, Bytes: len(value)}
		pending = appendCredentialGeneration(pending, parts)
	}
	if len(pending) != 0 {
		if err := s.savePending(service, account, pending); err != nil {
			return err
		}
	}
	active := old.Generation
	defer func() { _ = s.cleanPending(service, account, active, pending) }()
	for index := 0; index < parts.Count; index++ {
		part := encoded[index*credentialPartSize : min((index+1)*credentialPartSize, len(encoded))]
		if err := s.base.Set(service, credentialPartAccount(account, parts, index), part); err != nil {
			return err
		}
	}
	stored := value
	if parts.Generation != "" {
		raw, _ := json.Marshal(parts)
		stored = credentialPartsPrefix + string(raw)
	}
	if err := s.base.Set(service, account, stored); err != nil {
		return err
	}
	active = parts.Generation
	return nil
}

func (s splitCredentialStore) Delete(service, account string) error {
	value, err := s.base.Get(service, account)
	if err != nil && !errors.Is(err, keyring.ErrNotFound) {
		return err
	}
	pending, pendingErr := s.pending(service, account)
	if pendingErr != nil {
		return pendingErr
	}
	parts, split, parseErr := parseCredentialParts(value)
	if split && parseErr == nil {
		pending = appendCredentialGeneration(pending, parts)
	}
	if err := s.cleanPending(service, account, "", pending); err != nil {
		return err
	}
	if errors.Is(err, keyring.ErrNotFound) {
		return nil
	}
	return s.base.Delete(service, account)
}

// Retain a new connection before submitting its credential. A timed-out native
// write may still finish; the saved ID lets status and Disconnect recover it.
func retainNewConnection(staged, destination string) (bool, error) {
	if _, err := os.Lstat(destination); err == nil {
		return false, nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return false, err
	}
	if err := os.Rename(staged, destination); err != nil {
		return false, err
	}
	return true, nil
}

func forgetUnwrittenConnection(path string, retained bool, err error) {
	if retained && (!errors.Is(err, credentials.ErrUnavailable) || errors.Is(err, credentials.ErrWriteNotStarted)) {
		_ = os.Remove(path)
	}
}
