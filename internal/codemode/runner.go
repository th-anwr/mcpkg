// Package codemode implements a constrained WASM pilot, not JavaScript/Node.
// Run this package in the isolated executor service, never in the web server.
package codemode

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"time"

	"github.com/tetratelabs/wazero"
	"github.com/tetratelabs/wazero/api"
)

// Dispatcher must reauthorize EACH nested call using the real caller,
// immutable consent, quota, schema hash and credential/lease checks.
// Its implementation talks to the broker; it never returns credentials.
type Dispatcher interface {
	Call(context.Context, string, json.RawMessage) (json.RawMessage, error)
}

// Run executes one module. ABI: guest exports memory and run()->i64; run returns ptr<<32 | length.
// guest imports mcpkg.call(req_ptr,req_len,out_ptr,out_cap)->i32 length,
// with 0xffffffff indicating failure. Arguments are JSON {tool,arguments}.
func Run(ctx context.Context, wasm []byte, dispatch Dispatcher) ([]byte, error) {
	if len(wasm) == 0 || len(wasm) > 1<<20 || dispatch == nil {
		return nil, errors.New("codemode: invalid module")
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	rt := wazero.NewRuntimeWithConfig(ctx, wazero.NewRuntimeConfigInterpreter().
		WithMemoryLimitPages(256).WithCloseOnContextDone(true))
	defer func() { _ = rt.Close(context.Background()) }()
	calls, total := 0, 0
	var hostErr error
	_, err := rt.NewHostModuleBuilder("mcpkg").NewFunctionBuilder().WithFunc(
		func(callCtx context.Context, mod api.Module, ptr, size, out, capacity uint32) uint32 {
			fail := func() uint32 { hostErr = errors.New("codemode: nested call failed"); return ^uint32(0) }
			if hostErr != nil || calls >= 20 || size > 64<<10 || capacity == 0 || capacity > 256<<10 {
				return fail()
			}
			mem := mod.Memory()
			if mem == nil {
				return fail()
			}
			if _, ok := mem.Read(out, capacity); !ok {
				return fail()
			}
			raw, ok := mem.Read(ptr, size)
			if !ok {
				return fail()
			}
			var request struct {
				Tool      string          `json:"tool"`
				Arguments json.RawMessage `json:"arguments"`
			}
			decoder := json.NewDecoder(bytes.NewReader(raw))
			decoder.DisallowUnknownFields()
			if decoder.Decode(&request) != nil || decoder.Decode(new(any)) != io.EOF || request.Tool == "" {
				return fail()
			}
			if len(request.Arguments) == 0 {
				request.Arguments = json.RawMessage(`{}`)
			}
			// Copy guest memory before calling any external code.
			args := append(json.RawMessage(nil), request.Arguments...)
			calls++
			result, err := dispatch.Call(callCtx, request.Tool, args)
			if err != nil || len(result) > int(capacity) || len(result) > 256<<10 || total+len(result) > 1<<20 {
				return fail()
			}
			total += len(result)
			if !mem.Write(out, result) {
				return fail()
			}
			return uint32(len(result))
		}).Export("call").Instantiate(ctx)
	if err != nil {
		return nil, errors.New("codemode: host initialization failed")
	}
	// No WASI, environment, filesystem, sockets, clock or process imports.
	mod, err := rt.InstantiateWithConfig(ctx, wasm, wazero.NewModuleConfig().WithStartFunctions())
	if err != nil {
		return nil, errors.New("codemode: module rejected")
	}
	fn := mod.ExportedFunction("run")
	if fn == nil {
		return nil, errors.New("codemode: missing run export")
	}
	values, err := fn.Call(ctx)
	if err != nil || hostErr != nil || len(values) != 1 {
		return nil, errors.New("codemode: execution failed")
	}
	ptr, size := uint32(values[0]>>32), uint32(values[0])
	if size > 256<<10 {
		return nil, errors.New("codemode: output too large")
	}
	mem := mod.Memory()
	if mem == nil {
		return nil, errors.New("codemode: missing memory")
	}
	result, ok := mem.Read(ptr, size)
	if !ok {
		return nil, errors.New("codemode: invalid output")
	}
	return append([]byte(nil), result...), nil
}
