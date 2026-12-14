package bmaexecutor

import (
	"testing"
	"testing/synctest"
	"time"
)

func TestProcessDeliverySeparateStreams(t *testing.T) {
	c := &Client{}
	d := holdProcessDelivery(c, false)
	defer d.release()
	d.ended()
	d.read(ProcessReadResult{Stream: StreamStderr, State: ProcessKilled})
	d.read(ProcessReadResult{Stream: StreamStdout, State: ProcessRunning})
	d.read(ProcessReadResult{Stream: StreamStdout, State: ProcessKilled, Gap: true})
	d.read(ProcessReadResult{Stream: StreamStdout, State: ProcessKilled, Data: "YQ==", EOF: true})
	if c.Quiesce() {
		t.Fatal("stderr, a gap or a last chunk is not a final stdout read")
	}
	d.read(ProcessReadResult{Stream: StreamStdout, State: ProcessKilled})
	if !c.Quiesce() {
		t.Fatal("both streams drained but client still busy")
	}
}

func TestProcessDeliveryDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := &Client{}
		d := holdProcessDelivery(c, true)
		time.Sleep(2 * time.Minute)
		if c.Quiesce() {
			t.Fatal("expired before the process ended")
		}
		d.ended()
		time.Sleep(59 * time.Second)
		d.read(ProcessReadResult{Stream: StreamStdout, State: ProcessFailed, SessionOutputs: []SessionOutputReport{{Path: "report"}}})
		if c.Quiesce() {
			t.Fatal("expired early while outputs still pending")
		}
		// Even at expiry an actual read holds the connection until its reply.
		if !c.enterWork(MethodProcessRead) {
			t.Fatal("read refused")
		}
		_, last := c.Activity()
		time.Sleep(time.Second)
		synctest.Wait()
		if n, got := c.Activity(); n != 1 || !got.Equal(last) || c.Quiesce() {
			t.Fatalf("timeout must release only the delivery, without activity: work=%d last=%v", n, got)
		}
		d.read(ProcessReadResult{Stream: StreamStdout, State: ProcessFailed})
		d.release()
		c.leaveWork()
		if !c.Quiesce() {
			t.Fatalf("late read or cleanup leaked work: %d", work(c))
		}
	})
}
