package sqllog

import (
	"context"
	"sync"
	"time"

	"github.com/sirupsen/logrus"

	"github.com/k3s-io/kine/pkg/server"
)

const (
	gapLogInterval = 10 * time.Second
	fillRetryMin   = 5 * time.Millisecond
	fillRetryMax   = 250 * time.Millisecond
	// SQL Server accepts at most 1000 rows in one insert.
	fillBatchSize = 1000
)

// position is the revision up to which the poll loop has read every row.
//
// Databases hand out ids when a row is inserted, but show the row when its
// transaction commits, so MAX(id) can be above a row that has yet to appear.
// No row can still appear at or below the position. A revision that a client
// may start a watch from, or that compaction may reach, must not be above it.
type position struct {
	mu      sync.Mutex
	rev     int64
	changed chan struct{}
	// gap is the missing revision that keeps the position from advancing.
	gap      int64
	gapSince time.Time
}

func (p *position) get() int64 {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.rev
}

func (p *position) advance(rev int64) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if rev <= p.rev {
		return
	}
	p.rev = rev
	if p.gap <= rev {
		p.gap = 0
	}
	if p.changed != nil {
		close(p.changed)
		p.changed = nil
	}
}

// openGap records that rev is missing. It returns false if that was known.
func (p *position) openGap(rev int64) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.gap == rev {
		return false
	}
	p.gap, p.gapSince = rev, time.Now()
	return true
}

// waitFor returns once the position has reached rev.
func (s *SQLLog) waitFor(ctx context.Context, rev int64) error {
	for {
		p := &s.position
		p.mu.Lock()
		if p.rev >= rev {
			p.mu.Unlock()
			return nil
		}
		if p.changed == nil {
			p.changed = make(chan struct{})
		}
		changed := p.changed
		p.mu.Unlock()

		// Do not wait for the ticker of the poll loop.
		select {
		case s.notify <- rev:
		default:
		}

		select {
		case <-changed:
		case <-ctx.Done():
			return ctx.Err()
		case <-s.ctx.Done():
			return s.ctx.Err()
		}
	}
}

// settle returns the revision to list at, which is the latest one if revision
// is 0. It waits for the transactions that can still add a row at or below it,
// and not for any that start later.
func (s *SQLLog) settle(ctx context.Context, revision int64) (int64, error) {
	if revision > 0 && revision <= s.position.get() {
		return revision, nil
	}
	latest, err := s.d.CurrentRevision(ctx)
	if err != nil {
		return 0, err
	}
	if revision > latest {
		return latest, server.ErrFutureRev
	}
	if revision == 0 {
		revision = latest
	}
	return revision, s.waitFor(ctx, revision)
}

// reportGaps logs which revision holds back all watches and lists. It does not
// run in the poll loop, because a fill can block there until the transaction
// that took the revision ends.
func (s *SQLLog) reportGaps() {
	t := time.NewTicker(gapLogInterval)
	defer t.Stop()
	for {
		select {
		case <-s.ctx.Done():
			return
		case <-t.C:
		}
		s.position.mu.Lock()
		gap, open := s.position.gap, time.Since(s.position.gapSince)
		s.position.mu.Unlock()
		if gap != 0 && open > time.Second {
			logrus.Warnf("GAP revision=%d has been missing for %s, most likely its transaction is still open: watches and lists wait for it", gap, open.Round(time.Millisecond))
		}
	}
}

func (s *SQLLog) sleep(d time.Duration) {
	select {
	case <-time.After(d):
	case <-s.ctx.Done():
	}
}
