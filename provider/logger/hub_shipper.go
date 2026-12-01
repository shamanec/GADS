/*
 * This file is part of GADS.
 *
 * Copyright (c) 2022-2025 Nikola Shabanov
 *
 * This source code is licensed under the GNU Affero General Public License v3.0.
 * You may obtain a copy of the license at https://www.gnu.org/licenses/agpl-3.0.html
 */

package logger

import (
	"context"
	"fmt"
	"os"
	"sync"
	"time"

	"GADS/common/models"
	"GADS/provider/hubclient"
)

const (
	// hubLogBufferSize is the number of logs kept in memory while the hub is slow
	// or unreachable. When the buffer is full the oldest log is evicted.
	hubLogBufferSize = 10000
	// hubLogBatchSize caps the logs sent to the hub in one request
	hubLogBatchSize = 500
	// hubLogSendTimeout bounds one batch request
	hubLogSendTimeout = 10 * time.Second
	// hubLogRetryDelay is how long the shipper waits after a failed batch before trying again
	hubLogRetryDelay = 3 * time.Second
	// hubLogFailureReportInterval limits how often a failing hub is reported on stderr
	hubLogFailureReportInterval = time.Minute
)

// shippedLog is one buffered log on its way to the hub - either a provider log
// or an Appium plugin log, never both.
type shippedLog struct {
	// For a provider log the collection it is stored under (provider nickname or
	// device UDID), for an Appium log the device UDID
	collection  string
	providerLog *models.ProviderLog
	appiumLog   *models.AppiumPluginLog
}

// logShipper buffers provider and Appium logs and sends them to the hub in batches.
// A single shipper serves every logger of the provider process so a provider with
// many devices makes one request per batch, not one per device.
type logShipper struct {
	buffer *ring
	wakeCh chan struct{}
	// Serializes the background drain with a synchronous flush on fatal/panic
	sendMutex sync.Mutex

	failureMutex      sync.Mutex
	lastFailureReport time.Time
}

var (
	hubShipperOnce     sync.Once
	hubShipperInstance *logShipper
)

// hubShipper returns the process-wide log shipper, starting it on first use. It is
// created lazily because the hub and the provider are the same binary - a hub
// process never logs through this package and should not carry an idle shipper.
func hubShipper() *logShipper {
	hubShipperOnce.Do(func() {
		hubShipperInstance = &logShipper{
			buffer: newRing(hubLogBufferSize),
			wakeCh: make(chan struct{}, 1),
		}
		go hubShipperInstance.drain()
	})
	return hubShipperInstance
}

// ShipAppiumLog queues an Appium plugin log of a device for storage by the hub.
func ShipAppiumLog(udid string, appiumLog models.AppiumPluginLog) {
	hubShipper().enqueue(shippedLog{collection: udid, appiumLog: &appiumLog})
}

// flushHubLogs sends everything currently buffered and returns when done or on the
// first failure. Used right before the process exits or panics.
func flushHubLogs() {
	hubShipper().flush()
}

func (s *logShipper) enqueue(entry shippedLog) {
	s.buffer.push(entry)
	s.wake()
}

func (s *logShipper) wake() {
	select {
	case s.wakeCh <- struct{}{}:
	default:
	}
}

func (s *logShipper) drain() {
	for range s.wakeCh {
		if !s.flush() {
			// The hub did not take the batch - wait before trying again so an
			// unreachable hub is not hammered, then make sure another attempt happens
			time.Sleep(hubLogRetryDelay)
			s.wake()
		}
	}
}

// flush sends buffered logs batch by batch until the buffer is empty. It reports
// false when a batch could not be delivered; that batch is put back in the buffer.
func (s *logShipper) flush() bool {
	s.sendMutex.Lock()
	defer s.sendMutex.Unlock()

	for {
		batchEntries := make([]shippedLog, 0, hubLogBatchSize)
		for len(batchEntries) < hubLogBatchSize {
			entry, ok := s.buffer.pop()
			if !ok {
				break
			}
			batchEntries = append(batchEntries, entry)
		}
		if len(batchEntries) == 0 {
			return true
		}

		if err := sendLogBatch(batchEntries); err != nil {
			// Put the batch back in its original order, ahead of anything logged since.
			// If the buffer filled up in the meantime the oldest entries are the ones dropped.
			for entryIndex := len(batchEntries) - 1; entryIndex >= 0; entryIndex-- {
				if !s.buffer.pushFront(batchEntries[entryIndex]) {
					break
				}
			}
			s.reportFailure(err)
			return false
		}
	}
}

// sendLogBatch groups the entries the way the hub expects them and sends them.
func sendLogBatch(batchEntries []shippedLog) error {
	// Set at provider startup - logs produced before that have nowhere to go
	if hubclient.Default == nil {
		return fmt.Errorf("hub client is not set up yet")
	}

	logBatch := models.ProviderLogBatch{
		ProviderLogs: make(map[string][]models.ProviderLog),
		AppiumLogs:   make(map[string][]models.AppiumPluginLog),
	}
	for _, entry := range batchEntries {
		switch {
		case entry.providerLog != nil:
			logBatch.ProviderLogs[entry.collection] = append(logBatch.ProviderLogs[entry.collection], *entry.providerLog)
		case entry.appiumLog != nil:
			logBatch.AppiumLogs[entry.collection] = append(logBatch.AppiumLogs[entry.collection], *entry.appiumLog)
		}
	}

	ctx, cancel := context.WithTimeout(context.Background(), hubLogSendTimeout)
	defer cancel()
	return hubclient.Default.SendLogs(ctx, logBatch)
}

// reportFailure prints a delivery failure to stderr, at most once per
// hubLogFailureReportInterval. It must not go through a provider logger - that
// would queue yet another log for the hub that is failing.
func (s *logShipper) reportFailure(err error) {
	s.failureMutex.Lock()
	defer s.failureMutex.Unlock()
	if time.Since(s.lastFailureReport) < hubLogFailureReportInterval {
		return
	}
	s.lastFailureReport = time.Now()
	fmt.Fprintf(os.Stderr, "Failed to send logs to the hub, they stay buffered and delivery will be retried - %s\n", err)
}
