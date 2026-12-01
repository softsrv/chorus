# Browser source checks

`go test ./web -run '^TestClientJS_NoSwallowedErrors$'` scans the embedded browser JavaScript. The `ci` job runs it as part of the default Go test suite. The check forbids empty or comment-only `catch` blocks, blocks that only return nothing, `null` or `undefined`, and inline `.catch` arrow callbacks with the same outcomes. It is a source guard, not a JavaScript parser or a check of whether arbitrary handlers actually report failures.

Use `logFallback` for the storage and JSON-decoding fallbacks: give it a fixed diagnostic name and, for a response, its HTTP status. Do not pass exceptions, storage values, request payloads or response bodies. The API log panel displays those diagnostics even when the operation can continue.

If a silent handler is intentional, add a reason to the `browserCatchExceptions` inventory in `client_guards_test.go`. The entry must identify one occurrence by embedded file name (for example `js/api.js`), line, byte column and exact handler text starting at `catch`. Missing reasons, duplicate entries and entries that no longer match fail the check.

## Browser failure diagnostics

Report caught browser failures through `logClientError(operation, err)` in
`dom.js`. Use a fixed operation key, never a request path, ID or user input.
The sink emits one object to `console.error`. Its fields are:

- `{operation, cause: 'http', status, code_present}` for `ApiError` with an
  integer HTTP status of 100–599. `code_present` indicates a nonblank string
  only. The server owns its error codes; the client neither copies them into
  its records nor maintains a second registry.
- `{operation, cause: 'network'}` for the request module's status-0 `ApiError`.
- `{operation, cause: 'TypeError'|'SyntaxError'|'Error'}` for other failures.
  Unknown names, non-errors and invalid API statuses use `Error`.

The sink does not record exception text, stacks, credentials or payloads. It
is separate from user-facing error copy and the existing in-page API trace.

`go test ./web -run '^TestClientJS_NoConsole$'` runs in the default CI Go
suite. It permits exactly one `console.error(record)` statement in the named
sink and rejects other `console` identifier uses and literal `console` keys
on `window`, `self` and `globalThis` with a file and line. This covers dotted,
optional and computed access, including in template substitutions. It is a
token check, not a parser or an analysis of dynamic keys, escaped spellings,
or reflective data flow. Comments and literal text alone are not accesses.
