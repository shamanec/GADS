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
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"GADS/common/models"
	"GADS/provider/hubclient"
)

// fakeLogHub records the log batches a shipper sends and can be told to refuse them.
type fakeLogHub struct {
	mutex    sync.Mutex
	batches  []models.ProviderLogBatch
	refusing bool
}

func (h *fakeLogHub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h.mutex.Lock()
	defer h.mutex.Unlock()
	if h.refusing {
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	var batch models.ProviderLogBatch
	if err := json.NewDecoder(r.Body).Decode(&batch); err != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	h.batches = append(h.batches, batch)
	w.WriteHeader(http.StatusOK)
}

func (h *fakeLogHub) setRefusing(refusing bool) {
	h.mutex.Lock()
	defer h.mutex.Unlock()
	h.refusing = refusing
}

// startFakeLogHub points the provider hub client at a fake hub for the duration of the test.
func startFakeLogHub(t *testing.T) *fakeLogHub {
	t.Helper()
	fakeHub := &fakeLogHub{}
	server := httptest.NewServer(fakeHub)

	originalClient := hubclient.Default
	hubclient.Default = hubclient.New(server.URL, "provider-a", "gadsp_secret")
	t.Cleanup(func() {
		hubclient.Default = originalClient
		server.Close()
	})
	return fakeHub
}

// newTestShipper builds a shipper without the background drain goroutine so tests
// decide exactly when a flush happens.
func newTestShipper(bufferSize int) *logShipper {
	return &logShipper{
		buffer: newRing(bufferSize),
		wakeCh: make(chan struct{}, 1),
	}
}

func providerLogEntry(collection, message string) shippedLog {
	return shippedLog{collection: collection, providerLog: &models.ProviderLog{Message: message}}
}

func TestShipperGroupsLogsByCollection(t *testing.T) {
	fakeHub := startFakeLogHub(t)
	shipper := newTestShipper(100)

	shipper.enqueue(providerLogEntry("provider-a", "provider started"))
	shipper.enqueue(providerLogEntry("device-1", "device setup"))
	shipper.enqueue(providerLogEntry("provider-a", "provider ready"))
	shipper.enqueue(shippedLog{collection: "device-1", appiumLog: &models.AppiumPluginLog{Message: "appium log", SequenceNumber: 1}})

	require.True(t, shipper.flush())
	require.Len(t, fakeHub.batches, 1, "everything buffered fits one batch")

	batch := fakeHub.batches[0]
	require.Len(t, batch.ProviderLogs["provider-a"], 2)
	assert.Equal(t, "provider started", batch.ProviderLogs["provider-a"][0].Message)
	assert.Equal(t, "provider ready", batch.ProviderLogs["provider-a"][1].Message)
	require.Len(t, batch.ProviderLogs["device-1"], 1)
	require.Len(t, batch.AppiumLogs["device-1"], 1)
	assert.Equal(t, "appium log", batch.AppiumLogs["device-1"][0].Message)
}

func TestShipperSplitsLargeBacklogIntoBatches(t *testing.T) {
	fakeHub := startFakeLogHub(t)
	shipper := newTestShipper(hubLogBatchSize * 3)

	totalLogs := hubLogBatchSize*2 + 10
	for logNumber := range totalLogs {
		shipper.enqueue(providerLogEntry("provider-a", fmt.Sprintf("log %d", logNumber)))
	}

	require.True(t, shipper.flush())
	require.Len(t, fakeHub.batches, 3)

	deliveredLogs := 0
	for _, batch := range fakeHub.batches {
		assert.LessOrEqual(t, len(batch.ProviderLogs["provider-a"]), hubLogBatchSize)
		deliveredLogs += len(batch.ProviderLogs["provider-a"])
	}
	assert.Equal(t, totalLogs, deliveredLogs)
}

func TestShipperKeepsLogsInOrderWhenHubIsDown(t *testing.T) {
	fakeHub := startFakeLogHub(t)
	shipper := newTestShipper(100)

	fakeHub.setRefusing(true)
	shipper.enqueue(providerLogEntry("provider-a", "first"))
	shipper.enqueue(providerLogEntry("provider-a", "second"))
	require.False(t, shipper.flush(), "a refused batch must be reported as not delivered")

	// Logged while the hub was down, after the failed attempt
	shipper.enqueue(providerLogEntry("provider-a", "third"))

	fakeHub.setRefusing(false)
	require.True(t, shipper.flush())
	require.Len(t, fakeHub.batches, 1)

	deliveredMessages := []string{}
	for _, providerLog := range fakeHub.batches[0].ProviderLogs["provider-a"] {
		deliveredMessages = append(deliveredMessages, providerLog.Message)
	}
	assert.Equal(t, []string{"first", "second", "third"}, deliveredMessages)
}

func TestRingEvictsOldestWhenFull(t *testing.T) {
	buffer := newRing(2)
	buffer.push(providerLogEntry("c", "one"))
	buffer.push(providerLogEntry("c", "two"))
	buffer.push(providerLogEntry("c", "three"))

	first, ok := buffer.pop()
	require.True(t, ok)
	assert.Equal(t, "two", first.providerLog.Message)

	second, ok := buffer.pop()
	require.True(t, ok)
	assert.Equal(t, "three", second.providerLog.Message)

	_, ok = buffer.pop()
	assert.False(t, ok)
}

func TestRingPushFront(t *testing.T) {
	buffer := newRing(2)
	buffer.push(providerLogEntry("c", "newer"))

	require.True(t, buffer.pushFront(providerLogEntry("c", "older")))
	// Full now - the entry being returned is older than everything buffered and is the one to drop
	assert.False(t, buffer.pushFront(providerLogEntry("c", "oldest")))

	first, _ := buffer.pop()
	assert.Equal(t, "older", first.providerLog.Message)
	second, _ := buffer.pop()
	assert.Equal(t, "newer", second.providerLog.Message)
}
