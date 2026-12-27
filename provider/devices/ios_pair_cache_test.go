/*
 * This file is part of GADS.
 *
 * Copyright (c) 2022-2025 Nikola Shabanov
 *
 * This source code is licensed under the GNU Affero General Public License v3.0.
 * You may obtain a copy of the license at https://www.gnu.org/licenses/agpl-3.0.html
 */

package devices

import (
	"errors"
	"io"
	"os"
	"strings"
	"testing"

	ios "github.com/danielpaulus/go-ios/ios"

	"GADS/provider/config"
)

func TestClassifyLockdownSessionError(t *testing.T) {
	tests := []struct {
		name         string
		err          error
		wantRejected bool
	}{
		{name: "no error", err: nil},
		{name: "invalid host id", err: errors.New("failed to start new lockdown session: InvalidHostID"), wantRejected: true},
		// The same error as go-ios StartService wraps it
		{name: "wrapped invalid host id", err: errors.New("StartSession failed: {} error: failed to start new lockdown session: InvalidHostID"), wantRejected: true},
		// Errors unrelated to the pair record must keep it - dropping it costs a Trust dialog
		{name: "device gone mid-check", err: io.EOF},
		{name: "password protected", err: errors.New("failed to start new lockdown session: PasswordProtected")},
		{name: "lockdown connect failure", err: errors.New("Failed connecting to Lockdown with error code:3")},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got := classifyLockdownSessionError(test.err)
			if test.err == nil {
				if got != nil {
					t.Fatalf("expected nil, got %v", got)
				}
				return
			}
			if rejected := errors.Is(got, errPairRecordRejected); rejected != test.wantRejected {
				t.Fatalf("expected rejected %v, got %v (%v)", test.wantRejected, rejected, got)
			}
			if !errors.Is(got, test.err) {
				t.Fatalf("expected the original error to be kept, got %v", got)
			}
		})
	}
}

func TestRemoveCachedPairRecord(t *testing.T) {
	previousFolder := config.ProviderConfig.ProviderFolder
	config.ProviderConfig.ProviderFolder = t.TempDir()
	t.Cleanup(func() { config.ProviderConfig.ProviderFolder = previousFolder })

	udid := "00008030-000000000000002E"
	if err := savePairRecordToFile(udid, ios.PairRecord{HostID: "HOST"}); err != nil {
		t.Fatalf("failed to save pair record - %s", err)
	}

	if err := removeCachedPairRecord(udid); err != nil {
		t.Fatalf("expected the cached record to be removed, got %v", err)
	}
	if _, err := os.Stat(pairRecordCachePath(udid)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected the cache file to be gone, got %v", err)
	}
	// Nothing cached is not an error - the device just pairs again
	if err := removeCachedPairRecord(udid); err != nil {
		t.Fatalf("expected no error for a missing cache file, got %v", err)
	}
}

func TestDeletePairRecordMessage(t *testing.T) {
	msg := string(ios.ToPlistBytes(newDeletePairRecord("UDID")))
	for _, want := range []string{"DeletePairRecord", "kLibUSBMuxVersion", "<string>UDID</string>"} {
		if !strings.Contains(msg, want) {
			t.Fatalf("expected %q in the usbmuxd message, got %s", want, msg)
		}
	}
}
