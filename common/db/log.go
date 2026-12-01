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
	"fmt"

	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"
)

const (
	appiumLogDB   = "appium_logs_new"
	providerLogDB = "logs"
)

func (m *MongoStore) GetAppiumLogs(collectionName string, logLimit int) ([]models.AppiumPluginLog, error) {
	coll := m.GetCollectionWithDB(appiumLogDB, collectionName)
	findOptions := options.Find()
	findOptions.SetSort(bson.D{
		{Key: "timestamp", Value: -1},
		{Key: "sequenceNumber", Value: -1},
	})
	findOptions.SetLimit(int64(logLimit))

	return GetDocuments[models.AppiumPluginLog](m.Ctx, coll, bson.D{{}}, findOptions)
}

func (m *MongoStore) GetProviderLogs(collectionName string, logLimit int) ([]models.ProviderLog, error) {
	coll := m.GetCollectionWithDB(providerLogDB, collectionName)
	findOptions := options.Find()
	findOptions.SetSort(bson.D{{Key: "timestamp", Value: -1}})
	findOptions.SetLimit(int64(logLimit))

	return GetDocuments[models.ProviderLog](m.Ctx, coll, bson.D{{}}, findOptions)
}

func (m *MongoStore) AddAppiumLog(collectionName string, log models.AppiumPluginLog) error {
	coll := m.GetCollectionWithDB(appiumLogDB, collectionName)

	return InsertDocument(m.Ctx, coll, log)
}

// AddAppiumLogs stores a batch of Appium plugin logs for a device.
func (m *MongoStore) AddAppiumLogs(udid string, logs []models.AppiumPluginLog) error {
	if len(logs) == 0 {
		return nil
	}
	coll := m.GetCollectionWithDB(appiumLogDB, udid)

	documents := make([]any, len(logs))
	for logIndex := range logs {
		documents[logIndex] = logs[logIndex]
	}
	_, err := coll.InsertMany(m.Ctx, documents)
	return err
}

// AddProviderLogs stores a batch of provider logs in the given collection - the
// provider nickname for provider-level logs or a device UDID for device-level logs.
func (m *MongoStore) AddProviderLogs(collectionName string, logs []models.ProviderLog) error {
	if len(logs) == 0 {
		return nil
	}
	coll := m.GetCollectionWithDB(providerLogDB, collectionName)

	documents := make([]any, len(logs))
	for logIndex := range logs {
		documents[logIndex] = logs[logIndex]
	}
	_, err := coll.InsertMany(m.Ctx, documents)
	return err
}

// EnsureAppiumLogCollection makes sure the capped Appium log collection of a device
// and its sort index exist. Appium logs are high volume so each device gets a capped
// collection that discards the oldest entries on its own.
func (m *MongoStore) EnsureAppiumLogCollection(udid string) error {
	// A no-op when the collection already exists
	if err := m.CreateCappedCollectionWithDB(appiumLogDB, udid, 30000, 30); err != nil {
		return fmt.Errorf("failed to create capped Appium logs collection for device `%s` - %s", udid, err)
	}

	appiumCollectionIndexModel := mongo.IndexModel{
		Keys: bson.D{
			{Key: "timestamp", Value: 1},
			{Key: "session_id", Value: 1},
			{Key: "sequenceNumber", Value: 1},
		},
	}
	return m.AddCollectionIndexWithDB(appiumLogDB, udid, appiumCollectionIndexModel)
}
