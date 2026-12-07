package organizationrules

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zalando/go-keyring"

	"github.com/signalfx/obstudio/observer/internal/credentials"
)

type limitedTestKeyring struct {
	values         map[string]string
	writes, failAt int
	failDelete     string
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
func (s *limitedTestKeyring) Delete(_, id string) error {
	if id == s.failDelete {
		return errors.New("keychain delete failed")
	}
	if _, ok := s.values[id]; !ok {
		return keyring.ErrNotFound
	}
	delete(s.values, id)
	return nil
}

func TestCredentialStoreFailedDisconnectRetainsCleanupManifest(t *testing.T) {
	base := &limitedTestKeyring{values: map[string]string{}}
	store := splitCredentialStore{base}
	if err := store.Set("service", "account", strings.Repeat("secret", 1000)); err != nil {
		t.Fatal(err)
	}
	manifest := base.values["account"]
	parts, _, _ := parseCredentialParts(manifest)
	base.failDelete = credentialPartAccount("account", parts, 1)
	if err := store.Delete("service", "account"); err == nil || base.values["account"] != manifest {
		t.Fatal("failed deletion lost its retry information", err)
	}
	if _, ok := base.values[base.failDelete]; !ok {
		t.Fatal("test did not retain the failed credential chunk")
	}
	base.failDelete = ""
	if err := store.Delete("service", "account"); err != nil || len(base.values) != 0 {
		t.Fatal("retry could not remove a partially deleted generation", err)
	}
}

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

func TestCredentialRotationRetainsSupersededCleanupUntilDisconnect(t *testing.T) {
	for _, replacement := range []string{"new-pat", strings.Repeat("new-oauth", 700)} {
		t.Run(fmt.Sprint(len(replacement)), func(t *testing.T) {
			base := &limitedTestKeyring{values: map[string]string{}}
			store := splitCredentialStore{base}
			if err := store.Set("service", "account", strings.Repeat("old", 2000)); err != nil {
				t.Fatal(err)
			}
			old, _, _ := parseCredentialParts(base.values["account"])
			base.failDelete = credentialPartAccount("account", old, 1)
			if err := store.Set("service", "account", replacement); err != nil {
				t.Fatal(err)
			}
			if got, err := store.Get("service", "account"); err != nil || got != replacement {
				t.Fatal("new credential unavailable", err)
			}
			pending, err := store.pending("service", "account")
			if err != nil || len(pending) != 1 || pending[0].Generation != old.Generation {
				t.Fatal("superseded generation lost", pending, err)
			}
			if err := store.Delete("service", "account"); err == nil {
				t.Fatal("disconnect ignored obsolete credential")
			}
			base.failDelete = ""
			if err := store.Delete("service", "account"); err != nil || len(base.values) != 0 {
				t.Fatal("disconnect retry left credentials", base.values, err)
			}
		})
	}
}

func TestCredentialRotationRetriesCleanupOnNextUpdate(t *testing.T) {
	base := &limitedTestKeyring{values: map[string]string{}}
	store := splitCredentialStore{base}
	if err := store.Set("service", "account", strings.Repeat("old", 2000)); err != nil {
		t.Fatal(err)
	}
	old, _, _ := parseCredentialParts(base.values["account"])
	base.failDelete = credentialPartAccount("account", old, 1)
	if err := store.Set("service", "account", "next"); err != nil {
		t.Fatal(err)
	}
	base.failDelete = ""
	if err := store.Set("service", "account", "last"); err != nil {
		t.Fatal(err)
	}
	if len(base.values) != 1 || base.values["account"] != "last" {
		t.Fatal("cleanup was not retried")
	}
}

func TestCredentialRotationKeepsJournalWhenCleanupCheckpointFails(t *testing.T) {
	base := &limitedTestKeyring{values: map[string]string{}}
	store := splitCredentialStore{base}
	if err := store.Set("service", "account", strings.Repeat("old", 2000)); err != nil {
		t.Fatal(err)
	}
	base.failDelete = credentialCleanupAccount("account")
	if err := store.Set("service", "account", "new"); err != nil {
		t.Fatal(err)
	}
	if len(base.values) != 2 {
		t.Fatal("cleanup journal was not retained")
	}
	if err := store.Delete("service", "account"); err == nil {
		t.Fatal("disconnect ignored cleanup checkpoint failure")
	}
	base.failDelete = ""
	if err := store.Delete("service", "account"); err != nil || len(base.values) != 0 {
		t.Fatal("cleanup checkpoint retry failed", err)
	}
}

func TestCredentialAdapterPreservesSavedConnectionsAndCleanup(t *testing.T) {
	base := &limitedTestKeyring{values: map[string]string{"account": "existing-pat"}}
	store := systemCredentialStore{backend: credentialStoreBackend{splitCredentialStore{base}}}
	if got, err := store.Get("service", "account"); err != nil || got != "existing-pat" {
		t.Fatal("existing connection changed", got, err)
	}
	value := strings.Repeat("large-oauth-", 1000)
	if err := store.Set("service", "account", value); err != nil {
		t.Fatal(err)
	}
	if got, err := store.Get("service", "account"); err != nil || got != value {
		t.Fatal("split OAuth changed", err)
	}
	parts, _, _ := parseCredentialParts(base.values["account"])
	base.failDelete = credentialPartAccount("account", parts, 1)
	if err := store.Delete("service", "account"); err == nil {
		t.Fatal("failed disconnect reported success")
	}
	base.failDelete = ""
	if err := store.Delete("service", "account"); err != nil || len(base.values) != 0 {
		t.Fatal("cleanup did not resume", err, len(base.values))
	}
	if _, err := store.Get("service", "account"); !errors.Is(err, keyring.ErrNotFound) {
		t.Fatal("missing-credential compatibility changed", err)
	}
}

func TestNewConnectionRetainsReferenceOnlyForUncertainNativeWrites(t *testing.T) {
	for _, failure := range []error{credentials.ErrWritePending, credentials.ErrStorageRefused, credentials.ErrWriteNotStarted, errors.New("write rejected")} {
		t.Run(failure.Error(), func(t *testing.T) {
			directory := t.TempDir()
			staged, destination := filepath.Join(directory, "staged"), filepath.Join(directory, "connection.json")
			if err := os.WriteFile(staged, []byte(`{"id":"known"}`), 0600); err != nil {
				t.Fatal(err)
			}
			retained, err := retainNewConnection(staged, destination)
			if err != nil || !retained {
				t.Fatal(retained, err)
			}
			forgetUnwrittenConnection(destination, retained, failure)
			_, err = os.Stat(destination)
			wantRetained := errors.Is(failure, credentials.ErrUnavailable) && !errors.Is(failure, credentials.ErrWriteNotStarted)
			if wantRetained != (err == nil) {
				t.Fatalf("credential cleanup reference: retained=%v err=%v", wantRetained, err)
			}
		})
	}
}
