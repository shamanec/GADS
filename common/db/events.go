/*
 * This file is part of GADS.
 *
 * Copyright (c) 2022-2025 Nikola Shabanov
 *
 * This source code is licensed under the GNU Affero General Public License v3.0.
 * You may obtain a copy of the license at https://www.gnu.org/licenses/agpl-3.0.html
 */

package db

import "sync"

// Topics of the change events the store publishes.
const (
	TopicDevices    = "devices"
	TopicProviders  = "providers"
	TopicWorkspaces = "workspaces"
	TopicSettings   = "settings"
	TopicUsers      = "users"
	TopicFiles      = "files"
)

// Event tells subscribers that records of a topic changed.
type Event struct {
	Topic string
	// Primary key of the changed record, empty when several records changed
	Key string
}

// How many undelivered events a subscriber can accumulate before new ones are dropped for it
const subscriberBufferSize = 16

type subscriber struct {
	topics map[string]struct{}
	events chan Event
}

// eventBus fans change events out to in-process subscribers.
type eventBus struct {
	mutex            sync.RWMutex
	subscribers      map[int]*subscriber
	nextSubscriberID int
}

func newEventBus() *eventBus {
	return &eventBus{subscribers: make(map[int]*subscriber)}
}

// Subscribe returns a channel receiving the events of the given topics and a function
// that ends the subscription.
//
// Publishing never blocks: when a subscriber's buffer is full the event is dropped for
// it. Subscribers must therefore treat an event as "this topic changed, read it again"
// and not as a complete log of changes.
func (s *Store) Subscribe(topics ...string) (<-chan Event, func()) {
	newSubscriber := &subscriber{
		topics: make(map[string]struct{}, len(topics)),
		events: make(chan Event, subscriberBufferSize),
	}
	for _, topic := range topics {
		newSubscriber.topics[topic] = struct{}{}
	}

	bus := s.events
	bus.mutex.Lock()
	subscriberID := bus.nextSubscriberID
	bus.nextSubscriberID++
	bus.subscribers[subscriberID] = newSubscriber
	bus.mutex.Unlock()

	unsubscribe := func() {
		bus.mutex.Lock()
		delete(bus.subscribers, subscriberID)
		bus.mutex.Unlock()
	}
	return newSubscriber.events, unsubscribe
}

// publish notifies the subscribers of a topic. It is called after a write was committed.
func (s *Store) publish(topic, key string) {
	bus := s.events
	bus.mutex.RLock()
	defer bus.mutex.RUnlock()

	for _, currentSubscriber := range bus.subscribers {
		if _, subscribed := currentSubscriber.topics[topic]; !subscribed {
			continue
		}
		select {
		case currentSubscriber.events <- Event{Topic: topic, Key: key}:
		default:
			// The buffer is full, which already tells the subscriber to read again
		}
	}
}
