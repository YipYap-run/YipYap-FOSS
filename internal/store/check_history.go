package store

type CheckHistoryAttacher interface {
	AttachCheckHistory(history CheckStore) Store
}

func WithCheckHistory(base Store, history CheckStore) Store {
	if attacher, ok := base.(CheckHistoryAttacher); ok {
		return attacher.AttachCheckHistory(history)
	}
	return checkHistoryStore{Store: base, history: history}
}

type checkHistoryStore struct {
	Store
	history CheckStore
}

func (s checkHistoryStore) Checks() CheckStore {
	return s.history
}
