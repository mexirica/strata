// Package storage contains test storage implementations used by the project.
package storage

import (
	"errors"
	"fmt"
	"sync"

	objectstorage "github.com/mexirica/strata/internal/storage"
)

type Operation string

const (
	OpPut            Operation = "Put"
	OpPutIfNotExists Operation = "PutIfNotExists"
	OpGet            Operation = "Get"
	OpExists         Operation = "Exists"
	OpDelete         Operation = "Delete"
	OpListPage       Operation = "ListPage"
	OpListKeysPage   Operation = "ListKeysPage"
	OpBackup         Operation = "Backup"
	OpRestore        Operation = "Restore"
	OpClose          Operation = "Close"
)

type Phase string

const (
	Before Phase = "before"
	After  Phase = "after"
)

var ErrInjectedFailure = errors.New("injected object storage failure")

type InjectedError struct {
	Operation Operation
	Call      int
	Phase     Phase
	Cause     error
}

func (e *InjectedError) Error() string {
	message := fmt.Sprintf(
		"%s: operation=%s call=%d phase=%s",
		ErrInjectedFailure,
		e.Operation,
		e.Call,
		e.Phase,
	)
	if e.Cause != nil {
		message += ": " + e.Cause.Error()
	}
	return message
}

func (e *InjectedError) Unwrap() []error {
	if e.Cause == nil {
		return []error{ErrInjectedFailure}
	}
	return []error{ErrInjectedFailure, e.Cause}
}

// Rule counts calls per operation, including failed calls. Before prevents the
// backend call; After reports failure only when the backend succeeded, retaining
// any committed state. FailOn uses one-based call numbers; Every matches multiples.
// Once limits a rule to one injection per FailureStore instance.
type Rule struct {
	Operation Operation
	FailOn    []int
	Every     int
	Phase     Phase
	Once      bool
	Cause     error
}

type FailureStore struct {
	inner objectstorage.ObjectStorage
	rules []Rule

	mu     sync.Mutex
	counts map[Operation]int
	fired  []bool
}

var _ objectstorage.ObjectStorage = (*FailureStore)(nil)

func NewFailureStore(
	inner objectstorage.ObjectStorage,
	rules ...Rule,
) *FailureStore {
	copied := cloneRules(rules)

	return &FailureStore{
		inner:  inner,
		rules:  copied,
		counts: make(map[Operation]int),
		fired:  make([]bool, len(copied)),
	}
}

func cloneRules(rules []Rule) []Rule {
	copied := append([]Rule(nil), rules...)
	for i := range copied {
		copied[i].FailOn = append([]int(nil), copied[i].FailOn...)
	}
	return copied
}

func (s *FailureStore) nextCall(op Operation) int {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.counts[op]++
	return s.counts[op]
}

func (s *FailureStore) injected(
	op Operation,
	call int,
	phase Phase,
) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	for i, rule := range s.rules {
		if rule.Operation != op || rule.Phase != phase {
			continue
		}
		if rule.Once && s.fired[i] {
			continue
		}

		matches := false
		for _, wanted := range rule.FailOn {
			if call == wanted {
				matches = true
				break
			}
		}
		if rule.Every > 0 && call%rule.Every == 0 {
			matches = true
		}
		if !matches {
			continue
		}

		s.fired[i] = true
		return &InjectedError{
			Operation: op,
			Call:      call,
			Phase:     phase,
			Cause:     rule.Cause,
		}
	}

	return nil
}

func (s *FailureStore) before(op Operation) (int, error) {
	call := s.nextCall(op)
	return call, s.injected(op, call, Before)
}

func (s *FailureStore) after(
	op Operation,
	call int,
	innerErr error,
) error {
	if innerErr != nil {
		return innerErr
	}
	return s.injected(op, call, After)
}

func (s *FailureStore) Calls(op Operation) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.counts[op]
}
