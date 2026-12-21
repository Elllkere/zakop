package outboundpool

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/elllkere/zakop/internal/config"
)

type API interface {
	Delay(context.Context, string, string, time.Duration) error
	Selected(context.Context, string) (string, error)
	Select(context.Context, string, string) error
}

type Manager struct {
	Pools  []config.OutboundPool
	API    API
	Logf   func(string, ...any)
	mu     sync.Mutex
	active map[string]string
}

func New(cfg config.Config, api API, logf func(string, ...any)) *Manager {
	return &Manager{
		Pools:  append([]config.OutboundPool(nil), cfg.OutboundPools...),
		API:    api,
		Logf:   logf,
		active: map[string]string{},
	}
}

func (m *Manager) Run(ctx context.Context) error {
	if len(m.Pools) == 0 {
		<-ctx.Done()
		return nil
	}
	var wg sync.WaitGroup
	for _, pool := range m.Pools {
		pool := pool
		wg.Add(1)
		go func() {
			defer wg.Done()
			m.runPool(ctx, pool)
		}()
	}
	<-ctx.Done()
	wg.Wait()
	return nil
}

func (m *Manager) runPool(ctx context.Context, pool config.OutboundPool) {
	retry := time.Second
	interval := time.Duration(pool.CheckInterval) * time.Second
	failed := false
	for {
		selected, err := m.Check(ctx, pool)
		if ctx.Err() != nil {
			return
		}
		delay := interval
		if err != nil {
			if !failed {
				m.logf("outbound pool %s: %v", pool.Tag, err)
			}
			failed = true
			delay = retry
			retry *= 2
			if retry > 10*time.Second {
				retry = 10 * time.Second
			}
		} else {
			if failed {
				m.logf("outbound pool %s health checks recovered", pool.Tag)
			}
			failed = false
			retry = time.Second
			m.noteSelection(pool.Tag, selected)
		}
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			if !timer.Stop() {
				<-timer.C
			}
			return
		case <-timer.C:
		}
	}
}

func (m *Manager) Check(ctx context.Context, pool config.OutboundPool) (string, error) {
	var failures []string
	for _, outbound := range pool.Outbounds {
		testCtx, cancel := context.WithTimeout(ctx, 12*time.Second)
		err := m.API.Delay(testCtx, outbound, pool.CheckURL, 10*time.Second)
		cancel()
		if err != nil {
			failures = append(failures, outbound+": "+err.Error())
			continue
		}
		current, err := m.API.Selected(ctx, pool.Tag)
		if err != nil {
			return "", fmt.Errorf("read selection: %w", err)
		}
		if current != outbound {
			if err := m.API.Select(ctx, pool.Tag, outbound); err != nil {
				return "", fmt.Errorf("select %s: %w", outbound, err)
			}
		}
		return outbound, nil
	}
	return "", fmt.Errorf("no healthy outbound: %s", strings.Join(failures, "; "))
}

func (m *Manager) noteSelection(pool string, selected string) {
	m.mu.Lock()
	previous := m.active[pool]
	m.active[pool] = selected
	m.mu.Unlock()
	if previous != selected {
		m.logf("outbound pool %s selected %s", pool, selected)
	}
}

func (m *Manager) logf(format string, args ...any) {
	if m.Logf != nil {
		m.Logf(format, args...)
	}
}
