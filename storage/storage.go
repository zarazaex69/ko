package storage

import (
	"encoding/binary"
	"fmt"

	badger "github.com/dgraph-io/badger/v4"
)

type Store struct {
	db *badger.DB
}

func Open(path string) (*Store, error) {
	opts := badger.DefaultOptions(path)
	opts.Logger = nil
	db, err := badger.Open(opts)
	if err != nil {
		return nil, fmt.Errorf("open badger at %s: %w", path, err)
	}
	return &Store{db: db}, nil
}

func (s *Store) Close() error {
	return s.db.Close()
}

func (s *Store) HasWant(wantID int64) (bool, error) {
	var found bool
	err := s.db.View(func(txn *badger.Txn) error {
		key := wantKey(wantID)
		_, err := txn.Get(key)
		if err == badger.ErrKeyNotFound {
			return nil
		}
		if err != nil {
			return err
		}
		found = true
		return nil
	})
	return found, err
}

func (s *Store) MarkWant(wantID int64) error {
	return s.db.Update(func(txn *badger.Txn) error {
		return txn.Set(wantKey(wantID), []byte{1})
	})
}

func (s *Store) MarkWants(ids []int64) error {
	wb := s.db.NewWriteBatch()
	defer wb.Cancel()
	for _, id := range ids {
		if err := wb.Set(wantKey(id), []byte{1}); err != nil {
			return err
		}
	}
	return wb.Flush()
}

func (s *Store) AddChatID(chatID int64) error {
	return s.db.Update(func(txn *badger.Txn) error {
		return txn.Set(chatKey(chatID), []byte{1})
	})
}

func (s *Store) RemoveChatID(chatID int64) error {
	return s.db.Update(func(txn *badger.Txn) error {
		return txn.Delete(chatKey(chatID))
	})
}

func (s *Store) AllChatIDs() ([]int64, error) {
	var ids []int64
	err := s.db.View(func(txn *badger.Txn) error {
		prefix := []byte("chat:")
		opts := badger.DefaultIteratorOptions
		opts.Prefix = prefix
		it := txn.NewIterator(opts)
		defer it.Close()
		for it.Seek(prefix); it.ValidForPrefix(prefix); it.Next() {
			key := it.Item().Key()
			if len(key) != len(prefix)+8 {
				continue
			}
			id := int64(binary.BigEndian.Uint64(key[len(prefix):]))
			ids = append(ids, id)
		}
		return nil
	})
	return ids, err
}

func wantKey(id int64) []byte {
	buf := make([]byte, 5+8)
	copy(buf, "want:")
	binary.BigEndian.PutUint64(buf[5:], uint64(id))
	return buf
}

func chatKey(id int64) []byte {
	buf := make([]byte, 5+8)
	copy(buf, "chat:")
	binary.BigEndian.PutUint64(buf[5:], uint64(id))
	return buf
}
