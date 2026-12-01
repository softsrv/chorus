# Browser source checks

`go test ./web -run '^TestClientJS_NoSwallowedErrors$'` scans the embedded browser JavaScript. The `ci` job runs it as part of the default Go test suite. The check forbids empty or comment-only `catch` blocks, blocks that only return nothing, `null` or `undefined`, and inline `.catch` arrow callbacks with the same outcomes. It is a source guard, not a JavaScript parser or a check of whether arbitrary handlers actually report failures.

Use `logFallback` for the storage and JSON-decoding fallbacks: give it a fixed diagnostic name and, for a response, its HTTP status. Do not pass exceptions, storage values, request payloads or response bodies. The API log panel displays those diagnostics even when the operation can continue.

If a silent handler is intentional, add a reason to the `browserCatchExceptions` inventory in `client_guards_test.go`. The entry must identify one occurrence by embedded file name (for example `js/api.js`), line, byte column and exact handler text starting at `catch`. Missing reasons, duplicate entries and entries that no longer match fail the check.
