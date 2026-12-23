package store

import (
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"time"

	bolt "go.etcd.io/bbolt"

	"orchestrator/model"
)

var (
	bucketApplications = []byte("applications")
	bucketNodes        = []byte("nodes")
	bucketInstances    = []byte("instances")
	bucketEvents       = []byte("events")
)

const DefaultMaxEvents = 5000

type Store struct {
	database  *bolt.DB
	maxEvents uint64
}

func Open(path string) (*Store, error) {
	database, err := bolt.Open(path, 0o600, &bolt.Options{Timeout: 2 * time.Second})
	if err != nil {
		return nil, fmt.Errorf("open database %s: %w", path, err)
	}

	err = database.Update(func(transaction *bolt.Tx) error {
		for _, name := range [][]byte{bucketApplications, bucketNodes, bucketInstances, bucketEvents} {
			if _, err := transaction.CreateBucketIfNotExists(name); err != nil {
				return err
			}
		}

		return nil
	})
	if err != nil {
		_ = database.Close()

		return nil, fmt.Errorf("initialize database: %w", err)
	}

	return &Store{database: database, maxEvents: DefaultMaxEvents}, nil
}

func (store *Store) Close() error {
	return store.database.Close()
}

type Tx struct {
	transaction *bolt.Tx
	maxEvents   uint64
}

func (store *Store) Update(function func(*Tx) error) error {
	return store.database.Update(func(transaction *bolt.Tx) error {
		return function(&Tx{transaction: transaction, maxEvents: store.maxEvents})
	})
}

func put(bucket *bolt.Bucket, key string, value any) error {
	data, err := json.Marshal(value)
	if err != nil {
		return err
	}

	return bucket.Put([]byte(key), data)
}

func (transaction *Tx) PutApplication(application *model.Application) error {
	return put(transaction.transaction.Bucket(bucketApplications), application.Name, application)
}

func (transaction *Tx) DeleteApplication(name string) error {
	return transaction.transaction.Bucket(bucketApplications).Delete([]byte(name))
}

func (transaction *Tx) PutNode(node *model.Node) error {
	return put(transaction.transaction.Bucket(bucketNodes), node.ID, node)
}

func (transaction *Tx) PutInstance(instance *model.Instance) error {
	return put(transaction.transaction.Bucket(bucketInstances), instance.ID, instance)
}

func (transaction *Tx) DeleteInstance(id string) error {
	return transaction.transaction.Bucket(bucketInstances).Delete([]byte(id))
}

func (transaction *Tx) AddEvent(event *model.Event) error {
	bucket := transaction.transaction.Bucket(bucketEvents)

	sequence, err := bucket.NextSequence()
	if err != nil {
		return err
	}

	event.ID = strconv.FormatUint(sequence, 10)

	if err := put(bucket, string(sequenceKey(sequence)), event); err != nil {
		return err
	}

	if transaction.maxEvents == 0 || sequence <= transaction.maxEvents {
		return nil
	}

	cutoff := sequence - transaction.maxEvents

	var stale [][]byte

	cursor := bucket.Cursor()
	for key, _ := cursor.First(); key != nil && binary.BigEndian.Uint64(key) <= cutoff; key, _ = cursor.Next() {
		stale = append(stale, append([]byte(nil), key...))
	}

	for _, key := range stale {
		if err := bucket.Delete(key); err != nil {
			return err
		}
	}

	return nil
}

func sequenceKey(sequence uint64) []byte {
	key := make([]byte, 8)
	binary.BigEndian.PutUint64(key, sequence)

	return key
}

type State struct {
	Applications []model.Application
	Nodes        []model.Node
	Instances    []model.Instance
}

func (store *Store) Load() (State, error) {
	var state State

	err := store.database.View(func(transaction *bolt.Tx) error {
		var err error

		if state.Applications, err = list[model.Application](transaction, bucketApplications); err != nil {
			return err
		}

		if state.Nodes, err = list[model.Node](transaction, bucketNodes); err != nil {
			return err
		}

		state.Instances, err = list[model.Instance](transaction, bucketInstances)

		return err
	})

	return state, err
}

func (store *Store) Events(limit int) ([]model.Event, error) {
	if limit <= 0 {
		limit = 100
	}

	var events []model.Event

	err := store.database.View(func(transaction *bolt.Tx) error {
		cursor := transaction.Bucket(bucketEvents).Cursor()

		for key, value := cursor.Last(); key != nil && len(events) < limit; key, value = cursor.Prev() {
			var event model.Event
			if err := json.Unmarshal(value, &event); err != nil {
				return fmt.Errorf("decode event %x: %w", key, err)
			}

			events = append(events, event)
		}

		return nil
	})

	for left, right := 0, len(events)-1; left < right; left, right = left+1, right-1 {
		events[left], events[right] = events[right], events[left]
	}

	return events, err
}

func list[T any](transaction *bolt.Tx, name []byte) ([]T, error) {
	bucket := transaction.Bucket(name)
	if bucket == nil {
		return nil, errors.New("missing bucket " + string(name))
	}

	var items []T

	err := bucket.ForEach(func(key, value []byte) error {
		var item T
		if err := json.Unmarshal(value, &item); err != nil {
			return fmt.Errorf("decode %s/%s: %w", name, key, err)
		}

		items = append(items, item)

		return nil
	})

	return items, err
}
