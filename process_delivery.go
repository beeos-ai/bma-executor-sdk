package bmaexecutor

import "time"

// processDelivery keeps a planned reconnect from stranding a process between
// reads. Older harnesses treat a busy read as an unknown command outcome.
// The timer retains only this bookkeeping, not the process or its buffers.
// All mutable fields are protected by client.mu, the same lock as Quiesce.
type processDelivery struct {
	client                 *Client
	timer                  *time.Timer
	stdoutDone, stderrDone bool
	released               bool
}

func holdProcessDelivery(c *Client, merged bool) *processDelivery {
	if c == nil {
		return nil
	}
	c.holdWork()
	return &processDelivery{client: c, stderrDone: merged}
}

// Bound abandoned results from exit, never from launch or the latest read.
// This also leaves time for the harness's 30s pending-output retry window.
func (d *processDelivery) ended() {
	if d == nil {
		return
	}
	d.client.mu.Lock()
	defer d.client.mu.Unlock()
	if !d.released {
		d.timer = time.AfterFunc(time.Minute, d.release)
	}
}

func (d *processDelivery) read(r ProcessReadResult) {
	// A nonempty chunk, even with EOF, or a cursor gap needs another read.
	if d == nil || !endedProcessState(r.State) || r.Data != "" || r.Gap {
		return
	}
	for _, output := range r.SessionOutputs {
		if !output.Uploaded {
			return
		}
	}
	d.client.mu.Lock()
	defer d.client.mu.Unlock()
	if r.Stream == StreamStdout {
		d.stdoutDone = true
	} else if r.Stream == StreamStderr {
		d.stderrDone = true
	}
	if d.stdoutDone && d.stderrDone {
		d.releaseLocked()
	}
}

func (d *processDelivery) release() {
	if d == nil {
		return
	}
	d.client.mu.Lock()
	defer d.client.mu.Unlock()
	d.releaseLocked()
}

func (d *processDelivery) releaseLocked() {
	if d.released {
		return
	}
	d.released = true
	if d.timer != nil {
		d.timer.Stop()
	}
	// The read/stop request updates lastWork itself. Expiry is not activity
	// and must not restart the executor's quiet period.
	d.client.work--
}
