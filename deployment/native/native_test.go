// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package native

import (
	"context"
	"testing"

	"github.com/Cosmic-Developers-Union/assistant-sandbox/contract"
	"github.com/Cosmic-Developers-Union/assistant-sandbox/deployment"
	"github.com/Cosmic-Developers-Union/assistant-sandbox/vm/resources"
)

func TestNativeDeploymentPassesContractSuite(t *testing.T) {
	contract.Suite(t, func() (contract.Session, error) {
		runtime, err := New(context.Background(), Options{Seed: 7})
		if err != nil {
			return nil, err
		}
		return runtime.Session(), nil
	})
}

func TestDeterministicSeedProducesIdenticalControlSequences(t *testing.T) {
	run := func(t *testing.T) []struct {
		Seq  uint64
		PID  uint64
		Kind string
	} {
		t.Helper()
		runtime, err := New(t.Context(), Options{Seed: 42})
		if err != nil {
			t.Fatal(err)
		}
		defer func() {
			if err := runtime.Kernel.Close(context.Background()); err != nil {
				t.Error(err)
			}
		}()
		session := runtime.Session()
		var out syncBuffer
		process, err := session.Exec(context.Background(), contract.ExecSpec{
			Program: contract.FixtureEcho, Args: []string{"determinism"}, Dir: workRoot, Stdout: &out,
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := process.Wait(context.Background()); err != nil {
			t.Fatal(err)
		}
		events := runtime.Sequencer.Log()
		outEvents := make([]struct {
			Seq  uint64
			PID  uint64
			Kind string
		}, 0, len(events))
		for _, event := range events {
			outEvents = append(outEvents, struct {
				Seq  uint64
				PID  uint64
				Kind string
			}{event.Seq, event.PID, event.Kind})
		}
		return outEvents
	}
	first := run(t)
	second := run(t)
	if len(first) != len(second) {
		t.Fatalf("控制序列长度不一致: %d vs %d", len(first), len(second))
	}
	for i := range first {
		if first[i] != second[i] {
			t.Fatalf("第 %d 个控制事件不一致: %+v vs %+v", i, first[i], second[i])
		}
	}
}

type syncBuffer struct{ data []byte }

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.data = append(b.data, p...)
	return len(p), nil
}

func TestMatricesAreHonest(t *testing.T) {
	runtime, err := New(t.Context(), Options{})
	if err != nil {
		t.Fatal(err)
	}
	native := runtime.Matrix()
	if native.Name != "native" || native.Executors["builtin-go"] != deployment.Supported {
		t.Fatalf("native matrix=%+v", native)
	}

	if _, ok := native.Executors["unknown"]; ok {
		t.Fatal("不应声明未知执行器")
	}

	if native.AddressSpace != deployment.Partial {
		t.Fatalf("native 的地址空间应声明为 partial: %v", native.AddressSpace)
	}
}

func TestSessionBudgetRejectsOverspend(t *testing.T) {
	runtime, err := New(t.Context(), Options{
		Session: resources.Limits{Memory: 1 << 20, Work: 4},
		Process: resources.Limits{Memory: 1 << 20, Work: 4},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := runtime.Kernel.Close(context.Background()); err != nil {
			t.Error(err)
		}
	}()
	session := runtime.Session()
	var out syncBuffer

	for range 3 {
		process, err := session.Exec(context.Background(), contract.ExecSpec{
			Program: contract.FixtureEcho, Args: []string{"x"}, Dir: workRoot, Stdout: &out,
		})
		if err != nil {
			t.Fatal(err)
		}
		if state, err := process.Wait(context.Background()); err != nil || state.Code != 0 {
			t.Fatalf("预算内执行应成功: %+v err=%v", state, err)
		}
	}

	if _, err := session.Exec(context.Background(), contract.ExecSpec{
		Program: contract.FixtureEcho, Dir: workRoot, Stdout: &out,
	}); err == nil {
		t.Fatal("会话工作量预算耗尽后必须拒绝新任务")
	}
}
