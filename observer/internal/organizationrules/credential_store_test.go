package organizationrules

import (
	"errors"
	"strings"
	"testing"

	"github.com/zalando/go-keyring"
)

type limitedTestKeyring struct {
	values         map[string]string
	writes, failAt int
}

func (s *limitedTestKeyring) Get(_, id string) (string, error) {
	value, ok := s.values[id]
	if !ok {
		return "", keyring.ErrNotFound
	}
	return value, nil
}
func (s *limitedTestKeyring) Set(_, id, value string) error {
	s.writes++
	if s.writes == s.failAt {
		return errors.New("keychain write failed")
	}
	if len(value) > 2000 {
		return keyring.ErrSetDataTooBig
	}
	s.values[id] = value
	return nil
}
func (s *limitedTestKeyring) Delete(_, id string) error { delete(s.values, id); return nil }

func TestCredentialStoreSupportsLargeOAuthAndExistingPAT(t *testing.T) {
	base := &limitedTestKeyring{values: map[string]string{"account": "existing-pat"}}
	store := splitCredentialStore{base}
	if value, err := store.Get("service", "account"); err != nil || value != "existing-pat" {
		t.Fatal(value, err)
	}
	secret := strings.Repeat("OAuth-token-α-", 1000)
	if err := store.Set("service", "account", secret); err != nil {
		t.Fatal(err)
	}
	if value, err := store.Get("service", "account"); err != nil || value != secret {
		t.Fatal("large token round trip failed", err)
	}
	if len(base.values) < 2 {
		t.Fatal("did not exercise provider size limit")
	}
	if err := store.Set("service", "account", strings.Repeat("rotated-token", 500)); err != nil {
		t.Fatal(err)
	}
	if err := store.Set("service", "account", "new-pat"); err != nil {
		t.Fatal(err)
	}
	if len(base.values) != 1 || base.values["account"] != "new-pat" {
		t.Fatal("old parts survived replacement")
	}
	if err := store.Delete("service", "account"); err != nil || len(base.values) != 0 {
		t.Fatal(err)
	}
}

func TestCredentialStoreFailedRotationPreservesPreviousGeneration(t *testing.T) {
	for _, failedWrite := range []int{1, 3, 8} {
		base := &limitedTestKeyring{values: map[string]string{}}
		store := splitCredentialStore{base}
		previous := strings.Repeat("previous", 800)
		if err := store.Set("service", "account", previous); err != nil {
			t.Fatal(err)
		}
		count := len(base.values)
		base.failAt = base.writes + failedWrite
		if err := store.Set("service", "account", strings.Repeat("next", 2000)); err == nil {
			t.Fatal("failed update reported success")
		}
		value, err := store.Get("service", "account")
		if err != nil || value != previous || len(base.values) != count {
			t.Fatal("failed update changed previous credentials", failedWrite, err)
		}
	}
}

func TestCredentialStoreMissingPartFailsClosed(t *testing.T) {
	base := &limitedTestKeyring{values: map[string]string{}}
	store := splitCredentialStore{base}
	if err := store.Set("service", "account", strings.Repeat("secret", 1000)); err != nil {
		t.Fatal(err)
	}
	parts, _, _ := parseCredentialParts(base.values["account"])
	delete(base.values, credentialPartAccount("account", parts, 1))
	if value, err := store.Get("service", "account"); err == nil || value != "" {
		t.Fatal("partial secret was returned")
	}
	if err := store.Delete("service", "account"); err != nil || len(base.values) != 0 {
		t.Fatal("partial generation was not removed", err)
	}
}

func TestCredentialStoreReconnectReplacesCorruptManifest(t *testing.T) {
	for _, corrupt := range []string{"{", `{"generation":"invalid space","count":1,"bytes":5}`, `{"generation":"old","count":129,"bytes":5}`} {
		for _, replacement := range []string{"replacement-pat", strings.Repeat("replacement-oauth", 300)} {
			base := &limitedTestKeyring{values: map[string]string{"account": credentialPartsPrefix + corrupt}}
			store := splitCredentialStore{base}
			if _, err := store.Get("service", "account"); err == nil {
				t.Fatal("corrupt manifest accepted")
			}
			if err := store.Set("service", "account", replacement); err != nil {
				t.Fatalf("reconnect could not replace corrupt entry: %v", err)
			}
			got, err := store.Get("service", "account")
			if err != nil || got != replacement {
				t.Fatal("replacement credential did not roundtrip", err)
			}
		}
	}
}
