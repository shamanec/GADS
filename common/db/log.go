/*
 * This file is part of GADS.
 *
 * Copyright (c) 2022-2025 Nikola Shabanov
 *
 * This source code is licensed under the GNU Affero General Public License v3.0.
 * You may obtain a copy of the license at https://www.gnu.org/licenses/agpl-3.0.html
 */

package db

import (
	"GADS/common/models"
	"log/slog"
	"time"
)

const (
	// How many of the newest log entries are kept per provider log collection and per
	// device for Appium logs - older ones are removed by the trimmer
	maxLogsPerCollection = 30000
	logTrimInterval      = time.Minute
)

// GetAppiumLogs returns the newest Appium logs of a device, newest first.
func (s *Store) GetAppiumLogs(udid string, logLimit int) ([]models.AppiumPluginLog, error) {
	return queryRecords[models.AppiumPluginLog](s.logs, `
		SELECT data FROM appium_logs WHERE udid = ?
		ORDER BY timestamp DESC, sequence DESC LIMIT ?`, udid, logLimit)
}

// GetProviderLogs returns the newest logs of a collection, newest first. The collection
// is a provider nickname for provider level logs or a device UDID for device level logs.
func (s *Store) GetProviderLogs(collectionName string, logLimit int) ([]models.ProviderLog, error) {
	return queryRecords[models.ProviderLog](s.logs, `
		SELECT data FROM provider_logs WHERE collection = ?
		ORDER BY timestamp DESC, id DESC LIMIT ?`, collectionName, logLimit)
}

// AddAppiumLogs stores a batch of Appium plugin logs for a device.
func (s *Store) AddAppiumLogs(udid string, logs []models.AppiumPluginLog) error {
	if len(logs) == 0 {
		return nil
	}

	// One transaction for the whole batch - a commit per row would be far slower
	transaction, err := s.logs.Begin()
	if err != nil {
		return err
	}
	defer transaction.Rollback() //nolint:errcheck // a no-op after a successful commit

	insert, err := transaction.Prepare(`INSERT INTO appium_logs (udid, session_id, timestamp, sequence, data) VALUES (?, ?, ?, ?, ?)`)
	if err != nil {
		return err
	}
	defer insert.Close()

	for _, appiumLog := range logs {
		encoded, err := encodeRecord(appiumLog)
		if err != nil {
			return err
		}
		if _, err := insert.Exec(udid, appiumLog.SessionID, appiumLog.Timestamp, appiumLog.SequenceNumber, encoded); err != nil {
			return err
		}
	}
	return transaction.Commit()
}

// AddProviderLogs stores a batch of provider logs in the given collection - the
// provider nickname for provider-level logs or a device UDID for device-level logs.
func (s *Store) AddProviderLogs(collectionName string, logs []models.ProviderLog) error {
	if len(logs) == 0 {
		return nil
	}

	transaction, err := s.logs.Begin()
	if err != nil {
		return err
	}
	defer transaction.Rollback() //nolint:errcheck // a no-op after a successful commit

	insert, err := transaction.Prepare(`INSERT INTO provider_logs (collection, timestamp, data) VALUES (?, ?, ?)`)
	if err != nil {
		return err
	}
	defer insert.Close()

	for _, providerLog := range logs {
		encoded, err := encodeRecord(providerLog)
		if err != nil {
			return err
		}
		if _, err := insert.Exec(collectionName, providerLog.Timestamp, encoded); err != nil {
			return err
		}
	}
	return transaction.Commit()
}

// trimLogsPeriodically keeps the log tables bounded until the store is closed.
func (s *Store) trimLogsPeriodically() {
	ticker := time.NewTicker(logTrimInterval)
	defer ticker.Stop()

	for {
		select {
		case <-s.done:
			return
		case <-ticker.C:
			if err := s.trimLogs(maxLogsPerCollection); err != nil {
				slog.Warn("Failed to trim logs", "error", err)
			}
		}
	}
}

// trimLogs removes all but the newest `keep` entries of every provider log collection
// and of every device's Appium logs.
func (s *Store) trimLogs(keep int) error {
	// Row ids grow with insertion, so the newest entries of a group are the ones with
	// the highest ids. Only groups that exceed the limit are touched.
	_, err := s.logs.Exec(`
		DELETE FROM provider_logs WHERE id IN (
			SELECT id FROM (
				SELECT id, ROW_NUMBER() OVER (PARTITION BY collection ORDER BY id DESC) AS newest_rank
				FROM provider_logs
				WHERE collection IN (SELECT collection FROM provider_logs GROUP BY collection HAVING COUNT(*) > ?1)
			) WHERE newest_rank > ?1
		)`, keep)
	if err != nil {
		return err
	}

	_, err = s.logs.Exec(`
		DELETE FROM appium_logs WHERE id IN (
			SELECT id FROM (
				SELECT id, ROW_NUMBER() OVER (PARTITION BY udid ORDER BY id DESC) AS newest_rank
				FROM appium_logs
				WHERE udid IN (SELECT udid FROM appium_logs GROUP BY udid HAVING COUNT(*) > ?1)
			) WHERE newest_rank > ?1
		)`, keep)
	return err
}
