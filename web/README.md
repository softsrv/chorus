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

## API field spellings

`go test ./web -run '^TestBrowserAPIField'` checks the embedded `.js` files
under `app/js` and `static/js` against `API_FIELDS` in `app/js/contract.gen.js`.
It reports the client file (relative to `web/`), line, byte column and unknown
field. The default Go test suite runs this check in CI for both clients.

The guard checks lowercase snake_case dotted and optional selectors and
explicit `key:` or `'key':` spellings. In both `api.js` files it also checks
selectors on the `t`, `body` and `data` receivers for token and error fields.
This is a spelling inventory; the per-route request and response types are
in `API_ROUTES` and `API_TYPES` (see "API route table"), which this guard does
not read. It does not check
computed keys, shorthand properties, escaped spellings, other single-word
names or test fixtures. Open validation map lookups are not wire declarations;
any exception for an explicit access or client-only key is tied to its file
and token sequence in `contract_guard_test.go`.

After changing a Go JSON field declaration, regenerate the inventory from the
repository root with:

```sh
UPDATE_CONTRACT=1 go test ./internal/http/handlers -run '^TestAPIContractFresh$' -count=1
```

## API routes

`go test ./web -run '^TestBrowserRoutes'` compares direct `api`, `publicApi`,
`admin`, `ctx.admin`, `adminRequest`, and `request` calls in both browser
clients with `NewRouter`'s API mux registrations and its outer `/api/` mount,
including both refresh calls and the prefixes used at `fetch`. A helper is read
whether called plainly or optionally (`publicApi?.(...)`, `ctx?.admin(...)`);
a call through `.call`, `.apply` or `.bind` is reported as unresolved, never
skipped. The check
reports the source location and rejects unresolved methods and paths. Use
literal methods and written-out endpoint paths, including inside deferred
callbacks, rather than computing an endpoint suffix from a button action.

The guard understands literal and template paths, the grown-ups' `hpath`
helper (also passed to tools as `ctx.hpath`), and block-local `const base`
and `const path` aliases. Within a checked alias's declaring block, the alias
name is reserved for direct route reads and template interpolations; another
use makes the alias unresolved rather than risking a shadowed binding. The
check ignores query text and treats `hid`, `cid`, and `.id`/`.completion_id`
member chains (optionally URL encoded) as ID segments.
Literal segments must match literal Go segments: catch-alls, redirects and ID
wildcards cannot stand in for an endpoint. This is a source check of named
calls, not general JavaScript data-flow analysis or a test of authentication.

`go test ./web -run '^TestBrowserFetch'` keeps the network out of every other
file: outside each client's own `js/api.js`, no file the family app (`app`) or
the dev client (`static`) serves as JavaScript, at any depth and `.mjs`
included, may contain an identifier `fetch`, `XMLHttpRequest` or `sendBeacon`
(a call, a `window`/`globalThis`/`self` property, a reference), a quoted string
that is exactly one of those names (`globalThis['fetch']`), or a backtick
template with no substitution that is exactly one (``globalThis[`fetch`]``).
Each `api.js` must still hold exactly one `fetch` call, so a renamed file or a
removed call fails instead of leaving a dead exemption. This is a token check,
not a parser: escaped spellings, keys built at run time, `eval`, `new Function`
and dynamic `import()` are not decided, and a regex the tokenizer mistakes for
division can hide a later name. The route reader above only sees the
named helpers' calls in `app/js` and `static/js`; this guard is what keeps the
`fetch` they end in confined to `api.js`.

## Request bodies

`go test ./web -run '^TestBrowserPayload'` is the one source check of request
bodies, for both clients: the family app (`app/js`) and the dev client
(`static/js`), every file each serves as JavaScript, nested folders and `.mjs`
included, calls no JS test runs among them. It reads each `api`, `publicApi`,
`admin`, `ctx.admin`, `adminRequest` and `request` call with the route guard's
call reader and checks the body against its route's request type in the app's
`contract.gen.js` (`API_ROUTES`, `API_TYPES`, `API_REQUIRED`, read by
`loadAPIContract` in `contract_guard_test.go`):

- a body may send only keys its type declares, and a literal value must be of
  the declared kind (nested values are not checked);
- on every branch of a conditional, the body must carry all of the type's
  required keys (an absent or `undefined` body is an empty one, and a key whose
  value is a literal `undefined` is not sent: `JSON.stringify` drops it, so it
  neither supplies a required key nor counts as an extra one);
- a route with no request type takes no body (an absent argument, `undefined`
  or `{}`; `null` is a body);
- a body sent to a route missing from `API_ROUTES`, or by a call whose method
  or path cannot be resolved, fails.

Only an object literal's top-level keys count, and the route's `?query` is
ignored. The reader resolves object literals, conditionals of them, spreads of
those, and a local `const toBody = (v) => ({ ... })`; it does no other data
flow.

A body it cannot fully read (a local variable, a helper call, a spread of one)
passes only through `browserPayloadUnresolvedBodies` in
`payload_contract_test.go`, one table for both clients. Each entry names the
file, the exact call text and a reason, and must match exactly one live call
site: an entry with no site is stale, one that matches several is ambiguous
(give each of identical calls its `nth`), an unlisted unreadable call fails, a
blank reason fails, and the number of matched sites per client is pinned. The
readable keys of a listed body are still checked.

## API route table

The app's `contract.gen.js` exports `API_ROUTES`, `API_TYPES` and `API_REQUIRED` after
`API_FIELDS`, `LIMITS` and the avatar lists. All three are generated
from the Go route table `handlers.APIRoutes`
(`internal/http/handlers/route_table.go`), which owns each route's request and
response wire types. `API_ROUTES` maps each
`"METHOD /api/v1/..."` pattern, with the router's wildcard names, to the
request and response types of that route (`null` for no body); `API_TYPES`
spells each named type's fields. A field key ends in `?` when it is tagged
omitempty or omitzero. A `json.RawMessage` field takes its type from the
declared table `rawFieldTypes`
(`internal/http/handlers/contract_raw_test.go`), and an undeclared raw field
fails generation.

`API_REQUIRED` follows `API_TYPES`. For every struct a route request reaches it
lists the keys the Go struct marks `contract:"required"` (an empty list when it
has none). The marker is its own struct tag, never a json option, so the repo's
json tag lint is unaffected. The generator refuses it beside omitempty or
omitzero, with any value but `required`, and on a struct no request reaches.

The app module's last export, `API_ERROR_TYPES`, is generated from
`respond.ErrorBody` and `respond.ErrorDetail`. It uses the same named type
references and optional-field notation; `{string}` denotes the optional
`fields` object's string-valued entries. The dev module still exports only
`LIMITS`.

Regenerate with the command under "API field spellings".
`go test ./web -run '^TestBrowserContractExportOrder|^TestBrowserAPITypeKeys'`
pins both modules' export order and checks that every `API_TYPES` key is an
`API_FIELDS` spelling.

## Runtime checks for API fixtures

`make test-js` checks routed API calls exercised by opted-in family-app and
dev-client tests. `installFamilyFetch(t, routes)` and `installTypedFetch(t, routes)`
use the same checker in `web/jstest/wire-check.mjs` with the app module's
route, body and error schemas. The checker rejects undeclared request keys,
unexpected request bodies and wrong wire types; omitting a request key is not
itself a violation. Success and error fixtures must include their non-optional
fields. Use `typedRoutes(t, initial)` when a test adds or replaces handlers
after installation. Teardown restores fetch and fails the owning test on any
violation, even if the client catches an error. Bodyless 204s and unmatched-stub
404s retain their usual behavior, and the checker does not wait for deferred
fixtures abandoned on abort.

Dev-client inputs intentionally sent as typed are listed in
`web/jstest/wire-allowances.json`. A deliberately malformed reply is tagged at
its fixture with a reason; the exception applies only to that fixture object.
These runtime checks do not cover calls that the opted-in tests do not exercise.

## Form limits

The handler-side freshness test also checks `LIMITS`; use the same regeneration
command after changing a Go validation bound. `go test ./web -run
'^TestBrowserFormLimit'` checks the mapped app input and submit expressions for
exact references to the imported keys. An equal-valued literal or a different
key does not count. The `/dev/` client does not import app assets: its own
`static/js/contract.gen.js` exports the password floor, password byte ceiling,
and PIN digit count. The same freshness test and regeneration command cover
both modules. The dev adjustment amount minimum and reason length are still
checked as mirrors of the app module's generated values.

New-password forms count UTF-8 bytes and use the running minimum from
`GET /api/v1/auth/config` and the generated byte ceiling. If that read fails
or times out, the form identifies the generated floor as a default that the
server may exceed. Existing credentials are not subject to these checks.

Both clients use the generated ASCII PIN digit count in their PIN forms, and
the app PIN pad uses it for its dots and progress. The form guard checks the
named password and PIN sites and scans both clients for direct numeric
`minLength`/`maxLength` values (including quoted attributes). Only the
client-only worksheet title cap and the checked dev reason mirror are allowed
at their listed sites. The quest age picker’s upper cap and worksheet
numeric limits are client policy; the birthday hint uses the household date.
This is a source guard, not a general check of computed JavaScript bounds.
