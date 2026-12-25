# Doubao real-time speech integration

Version 1.0.7 introduced real-time speech as a separate runtime capability. The `speech` package defines a vendor-independent contract for persistent sessions. The `adapter/speech/doubao` package implements the Doubao JSON WebSocket protocol independently of `model.Model` and the Agent's standard LLM request path.

```text
Browser (WebSocket/WebRTC data)
        ⇅ PCM and control events
Application web backend
        ⇅ speech.Session
Doubao realtime adapter
        ⇅ JSON WebSocket
Doubao Real-Time Speech 3.0
        ⇢ tool.Registry (function calls only)
```

## Getting started

```go
client, err := doubao.New(doubao.Config{
    APIKey: os.Getenv("DOUBAO_REALTIME_API_KEY"),
})
if err != nil { return err }

tools, err := speech.RegistryToolSet(registry, nil)
if err != nil { return err }

config := doubao.DefaultSession(
    "You are a customer support assistant. Give concise, accurate answers.",
    "zh_female_xiaohe_jupiter_bigtts",
)
config.Tools = tools.Definitions
config.Extension = map[string]any{
    "asr": map[string]any{"extra": map[string]any{}},
    "tts": map[string]any{"extra": map[string]any{}},
    "dialog": map[string]any{"extra": map[string]any{
        "enable_loudness_norm": true,
    }},
}

session, err := client.Open(requestContext, config)
if err != nil { return err }
defer session.Close(context.Background())
```

For 16 kHz mono signed 16-bit little-endian PCM, send 640 bytes from the browser every 20 ms.

```go
if err := session.SendAudio(ctx, browserAudioFrame); err != nil { return err }
```

The backend receive loop forwards normalized events. The adapter has already decoded Base64 audio.

```go
for {
    event, err := session.Recv(ctx)
    if err != nil { return err }
    switch event.Type {
    case speech.EventAudioDelta:
        // Send a binary frame to the browser. The default is 24 kHz pcm_s16le.
        if err := browser.WriteBinary(event.Audio); err != nil { return err }
    case speech.EventTranscriptionDelta, speech.EventTranscriptionDone,
         speech.EventTextDelta, speech.EventTextDone:
        if err := browser.WriteJSON(event); err != nil { return err }
    case speech.EventFunctionCalls:
        // Calls in one event run concurrently. Return one batch keyed by call_id.
        if err := session.ExecuteFunctionCalls(ctx, tools.Executor, event.FunctionCalls...); err != nil {
            logger.Error("voice tool call", "error", err)
        }
    case speech.EventError:
        // ProviderError.Retryable indicates a 5xx. Reconnect at a session boundary.
        return event.ProviderError
    }
}
```

Call `SetMuted(ctx, true)` when the browser mutes the microphone and `SetMuted(ctx, false)` when it resumes. Simply stopping the audio stream can cause the server to close the connection after an input timeout. Use `CancelResponse` to interrupt a reply, `Say` to initiate speech and `ReplaceSpeech` to change the current reply.

## Function calls and authorization

`speech.RegistryToolSet` reuses `tool.Registry` for parameter schemas, input and output validation, timeouts and streaming tool aggregation. The adapter maps tool IDs to valid Doubao wire names, such as `weather.current` to `weather_current`, then resolves the exact original ID for execution.

By default, tools that require confirmation cannot run during a voice call. If the web layer already verifies identity and permissions, supply an explicit authorizer.

```go
tools, err := speech.RegistryToolSet(registry,
    func(ctx context.Context, spec tool.Spec, call speech.FunctionCall) error {
        return authorizeVoiceTool(ctx, currentUser, spec, call)
    },
)
```

When a tool fails, the adapter sends a structured error with the same `call_id` so the model can continue. `ExecuteFunctionCalls` also returns an aggregate error for logging and monitoring.

## Session lifecycle in production

- Create one `speech.Session` per browser call. Never share a session across users.
- Send PCM at real-time playback speed. Avoid bursts.
- End each session with `Close`. It waits for `session.closed` before disconnecting the WebSocket.
- Start a new session after a network interruption or retryable 5xx. Never replay old audio or calls automatically.
- Save `session.ID()` to resume a previous session where Doubao supports it. Pass the ID to `Update` when updating configuration.
- A `Session` supports one receive loop and multiple concurrent senders. It serializes WebSocket writes internally.

See `examples/12-doubao-realtime` for a complete PCM example that runs without a sound card.
