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
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	ios "github.com/danielpaulus/go-ios/ios"

	"GADS/provider/config"
	"GADS/provider/logger"
)

// pairRecordCachePath returns the file path for storing a cached pair record for the given device
func pairRecordCachePath(udid string) string {
	return filepath.Join(config.ProviderConfig.ProviderFolder, "pair_records", udid+".json")
}

// savePairRecordToFile persists an ios.PairRecord to disk so it survives provider restarts.
// The file is stored at {providerFolder}/pair_records/{udid}.json with mode 0600.
func savePairRecordToFile(udid string, record ios.PairRecord) error {
	dir := filepath.Dir(pairRecordCachePath(udid))
	if err := os.MkdirAll(dir, 0755); err != nil {
		return err
	}
	data, err := json.Marshal(record)
	if err != nil {
		return err
	}
	return os.WriteFile(pairRecordCachePath(udid), data, 0600)
}

// cachePairRecord reads the current pair record from usbmuxd and saves it to disk.
// No-op when pair cache is disabled.
func cachePairRecord(udid string) {
	if !config.ProviderConfig.UseIOSPairCache {
		return
	}
	record, err := ios.ReadPairRecord(udid)
	if err != nil || record.HostID == "" {
		return
	}
	if err := savePairRecordToFile(udid, record); err != nil {
		logger.ProviderLogger.LogWarnf("ios_device_setup", "Failed to cache pair record for device `%s` - %s", udid, err)
	} else {
		logger.ProviderLogger.LogInfof("ios_device_setup", "Cached pair record for device `%s`", udid)
	}
}

// restorePairRecordToUsbmuxd loads a cached pair record from disk and pushes it back
// into usbmuxd's in-memory state via a SavePairRecord message.
// Returns nil on success; non-nil if no cache file exists or the save fails.
func restorePairRecordToUsbmuxd(udid string) error {
	data, err := os.ReadFile(pairRecordCachePath(udid))
	if err != nil {
		return err // no cached record
	}

	var record ios.PairRecord
	if err := json.Unmarshal(data, &record); err != nil {
		return fmt.Errorf("restorePairRecordToUsbmuxd: Failed to parse cached pair record - %s", err)
	}

	recordBytes := ios.ToPlistBytes(record)

	msg := ios.SavePair{
		BundleID:            "gads.ios.control",
		ClientVersionString: "gads-1.0.0",
		MessageType:         "SavePairRecord",
		ProgName:            "gads",
		LibUSBMuxVersion:    3,
		PairRecordID:        udid,
		PairRecordData:      recordBytes,
	}

	muxConn, err := ios.NewUsbMuxConnectionSimple()
	if err != nil {
		return fmt.Errorf("restorePairRecordToUsbmuxd: Failed to connect to usbmuxd - %s", err)
	}
	defer muxConn.Close()

	if err := muxConn.Send(msg); err != nil {
		return fmt.Errorf("restorePairRecordToUsbmuxd: Failed to send SavePairRecord - %s", err)
	}

	resp, err := muxConn.ReadMessage()
	if err != nil {
		return fmt.Errorf("restorePairRecordToUsbmuxd: Failed to read SavePairRecord response - %s", err)
	}

	muxResponse := ios.MuxResponsefromBytes(resp.Payload)
	if !muxResponse.IsSuccessFull() {
		return fmt.Errorf("restorePairRecordToUsbmuxd: usbmuxd rejected SavePairRecord - %+v", muxResponse)
	}
	return nil
}

// errPairRecordRejected marks a pair record the device no longer accepts.
var errPairRecordRejected = errors.New("device rejected the pair record")

// classifyLockdownSessionError tells a rejected pair record from any other
// StartSession failure. go-ios returns the lockdown error as plain text, so
// InvalidHostID - the device does not know this host - is matched by name.
// Every other error (device unplugged mid-check, I/O) is returned as is:
// dropping the record on those would cost the user a Trust dialog for nothing.
func classifyLockdownSessionError(err error) error {
	if err != nil && strings.Contains(err.Error(), "InvalidHostID") {
		return fmt.Errorf("%w - %w", errPairRecordRejected, err)
	}
	return err
}

// validatePairRecord opens a lockdown session with the pair record usbmuxd
// holds for the device. It returns errPairRecordRejected when the device
// refuses the record.
func validatePairRecord(device ios.DeviceEntry) error {
	muxConn, err := ios.NewUsbMuxConnectionSimple()
	if err != nil {
		return fmt.Errorf("validatePairRecord: Failed to connect to usbmuxd - %w", err)
	}
	record, err := muxConn.ReadPair(device.Properties.SerialNumber)
	if err != nil {
		muxConn.Close()
		return fmt.Errorf("validatePairRecord: Failed to read pair record - %w", err)
	}
	if record.HostID == "" {
		muxConn.Close()
		return fmt.Errorf("%w - the record has no HostID", errPairRecordRejected)
	}
	// ConnectLockdown and the lockdown connection reuse the usbmuxd socket.
	lockdown, err := muxConn.ConnectLockdown(device.DeviceID)
	if err != nil {
		muxConn.Close()
		return fmt.Errorf("validatePairRecord: Failed to connect to lockdown - %w", err)
	}
	if _, err := lockdown.StartSession(record); err != nil {
		// No session to stop gracefully - just drop the connection
		muxConn.Close()
		return classifyLockdownSessionError(err)
	}
	lockdown.Close()
	return nil
}

// deletePairRecord is the usbmuxd DeletePairRecord message - go-ios has no helper for it.
type deletePairRecord struct {
	BundleID            string
	ClientVersionString string
	MessageType         string
	ProgName            string
	LibUSBMuxVersion    uint32 `plist:"kLibUSBMuxVersion"`
	PairRecordID        string
}

func newDeletePairRecord(udid string) deletePairRecord {
	return deletePairRecord{
		BundleID:            "gads.ios.control",
		ClientVersionString: "gads-1.0.0",
		MessageType:         "DeletePairRecord",
		ProgName:            "gads",
		LibUSBMuxVersion:    3,
		PairRecordID:        udid,
	}
}

// deletePairRecordFromUsbmuxd removes the pair record usbmuxd holds for the device.
func deletePairRecordFromUsbmuxd(udid string) error {
	muxConn, err := ios.NewUsbMuxConnectionSimple()
	if err != nil {
		return fmt.Errorf("deletePairRecordFromUsbmuxd: Failed to connect to usbmuxd - %w", err)
	}
	defer muxConn.Close()

	if err := muxConn.Send(newDeletePairRecord(udid)); err != nil {
		return fmt.Errorf("deletePairRecordFromUsbmuxd: Failed to send DeletePairRecord - %w", err)
	}

	resp, err := muxConn.ReadMessage()
	if err != nil {
		return fmt.Errorf("deletePairRecordFromUsbmuxd: Failed to read DeletePairRecord response - %w", err)
	}

	muxResponse := ios.MuxResponsefromBytes(resp.Payload)
	if !muxResponse.IsSuccessFull() {
		return fmt.Errorf("deletePairRecordFromUsbmuxd: usbmuxd rejected DeletePairRecord - %+v", muxResponse)
	}
	return nil
}

// removeCachedPairRecord deletes the cached pair record file of the device.
// A missing file is not an error.
func removeCachedPairRecord(udid string) error {
	err := os.Remove(pairRecordCachePath(udid))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}
