// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

//go:build js && wasm

package main

import (
	"context"
	"syscall/js"
	"time"

	"github.com/Cosmic-Developers-Union/assistant-sandbox/nano"
)

func main() {
	ctx := context.Background()
	vm, err := nano.Create(ctx)
	if err != nil {
		panic(err)
	}
	shell, err := vm.Shell(ctx)
	if err != nil {
		panic(err)
	}
	js.Global().Set("nanoStep", async(func(args []js.Value) (any, error) {
		ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		output, err := shell.Step(ctx, []byte(args[0].String()))
		return map[string]any{"text": string(output.Data), "code": output.Status, "done": output.Done}, err
	}))
	js.Global().Set("nanoSave", async(func([]js.Value) (any, error) {
		data, err := vm.Snapshot(ctx)
		if err != nil {
			return nil, err
		}
		buffer := js.Global().Get("Uint8Array").New(len(data))
		js.CopyBytesToJS(buffer, data)
		return buffer, nil
	}))
	js.Global().Set("nanoRestore", async(func(args []js.Value) (any, error) {
		data := make([]byte, args[0].Get("byteLength").Int())
		js.CopyBytesToGo(data, args[0])
		return nil, vm.Restore(ctx, data)
	}))
	js.Global().Call("postMessage", map[string]any{"type": "ready"})
	select {}
}

func async(run func([]js.Value) (any, error)) js.Func {
	return js.FuncOf(func(_ js.Value, args []js.Value) any {
		fn := js.FuncOf(func(_ js.Value, callbacks []js.Value) any {
			go func() {
				value, err := run(args)
				if err != nil {
					callbacks[1].Invoke(js.Global().Get("Error").New(err.Error()))
					return
				}
				callbacks[0].Invoke(value)
			}()
			return nil
		})
		defer fn.Release()
		return js.Global().Get("Promise").New(fn)
	})
}
