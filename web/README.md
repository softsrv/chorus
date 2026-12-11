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
This is a spelling inventory, not an endpoint schema: it does not check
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
including both refresh calls and the prefixes used at `fetch`. The check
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

## Family-app inline request keys

`go test ./web -run '^TestBrowserPayloads'` checks known `API_FIELDS` keys
in inline third-argument objects on resolved `POST`, `PUT`, `PATCH` and
`DELETE` calls under `app/js/`. The check uses the route guard's method and
path rules and looks up the request in `API_ROUTES` and `API_TYPES`. A known
key on the wrong route is reported with the route and the key's source
location. This runs in the default Go suite alongside the independent route
and field spelling checks.

This check covers top-level `key: value`, unescaped quoted keys and shorthand
properties. It does not follow variables or helpers that construct bodies,
inspect nested keys or spread contents, resolve computed keys, or validate
field values or required fields. The static client is not part of this check.

## API route table

`contract.gen.js` also exports `API_ROUTES` and `API_TYPES`, generated after
`API_FIELDS`, `LIMITS` and the other exports above them from the Go route
table `handlers.APIRoutes` (`internal/http/handlers/route_table.go`), the one
owner of each route's request and response wire types. `API_ROUTES` maps each
`"METHOD /path"` (without the `/api/v1` prefix, with the router's wildcard
names) to the request and response types of that route; `API_TYPES` spells
each named type. A `json.RawMessage` field takes its type from the declared
table `rawFieldTypes` (`internal/http/handlers/contract_raw_test.go`: integer,
integer|null, date|null or uuid|null), and an undeclared raw field fails
generation. Regenerate with the command under "API field
spellings".

`NewRouter` registers every API route through one registry
(`internal/http/routes.go`) and panics at startup unless the routes it
registers are exactly the table's (HEAD aliases of GET routes are not
declared): a route added to or removed from `router.go` without the table, or
the reverse, fails the default Go tests. Every API pattern must be
`"METHOD /api/v1/..."` of literal or `{name}` segments; the one methodless
pattern is the `/api/` fallback that answers unknown API paths with a JSON
404, and no other mux may register anything at or under `/api` (a top-level
pattern's first segment is compared after the percent-unescaping ServeMux
applies, so `/%61pi/...` is refused too). The registry keeps its ServeMux
where no other code can name it and refuses a registration once the table
check has run. The handlers
package tests require every request body to be decoded into a named type the
table lists. The intended integration check compares each route's observed
request and response types with the table.

## Dev-client request bodies

`go test ./web -run '^TestBrowserPayload'` reads every call in `static/js`
that sends a body against that route's request type in `API_ROUTES` and
`API_TYPES`: a body written as an object literal (or as a local `toBody(...)`
arrow, or as the values a `dom.js` `form()` hands its `onSubmit` as the first
parameter, read from its field specs; the second parameter is the form) may
only use keys the type declares, a literal value (string, number,
`true`/`false`, `null`, grouping parentheses removed) must be of the field's
kind, and a body sent to a route with no request type fails. An explicit
`null` body is sent (`JSON.stringify(null)`) and so is checked; only an omitted
body or one that is exactly `undefined` is none (`void 0 ?? {...}` is a body). A body or spread the guard cannot read (a
variable or a call) is allowed only where `browserPayloadUnresolvedBodies`
names it by file, `METHOD /path` and body (or `...spread`) text, with the
number of sites; a stale entry fails.
Computed values (`toNum(...)`, a conditional) are not literals and are not
kind-checked, so the dev client's send-as-typed numbers stay allowed. This is a
source check of the dev client only; the app client's static payloads are
checked by `TestBrowserPayloadsMatchRouteRequests` (`app_payload_contract_test.go`).

`TestBrowserPayloadScope` keeps the app client's tests and fixtures out of any
typed check: no script that is or reaches `jstest/family-app-boot.mjs`
(through any chain of relative imports, `.mjs`, `.js` or `.cjs`, that stays
inside `web/`) may reach `jstest/typed-fetch.mjs` or `jstest/wire-check.mjs`,
and `harness.mjs` may reach neither. Each specifier is resolved from the
importing file's repo-relative path, so a chain through a module elsewhere in
`web/` (beside `jstest`) is followed, and so is one specifier that spells a
path through the checkout root back into `web/` (`../../web/jstest/x.mjs`).
The scan reads only `web/`: a module that resolves outside `web/` is a leaf and
is not followed, so a chain that passes through a module outside `web/` (say a
helper under `.github/` that imports back into `web/jstest`) is not checked.
That is the check's known, accepted limit. A dynamic `import()` whose path is
not a literal fails the scan.

`installTypedFetch` (`jstest/typed-fetch.mjs`) serves a route registry it owns
(`typedRoutes`): every handler key is checked against `API_ROUTES` the moment
it is registered, at install or later, whether or not a request reaches it
(a plain routes object is copied and frozen, so a later write throws). A key
may use the route's `{name}` segments to answer every path of that shape. A
request body is checked before the handler runs, so a throwing stub cannot
hide a violation.

## Family-app payload tests

The family-app flow suites opt in with `installFamilyFetch(t, routes)` from
`jstest/family-app-boot.mjs`. `make test-js` checks each serialized request and
served fixture against `API_ROUTES` and `API_TYPES`, and checks HTTP error
replies against the generated `API_ERROR_TYPES`. A mismatch names the route,
direction and field, and fails the owning test at teardown even if the app
caught the fetch rejection. Reinstalling a fixture does not clear failures.

Requests check the types of fields that are sent, not whether a field is
required. Responses must include all non-optional fields; `204` fixtures use
`null`, not `{}`. These are checks of JSON types, not semantic validation of
IDs or date strings. Only exercised calls and replies are checked, and the
legacy `/dev/` harness is not opted in.

## Form limits

The handler-side freshness test also checks `LIMITS`; use the same regeneration
command after changing a Go validation bound. `go test ./web -run
'^TestBrowserFormLimit'` checks the mapped app input and submit expressions for
exact references to the imported keys. An equal-valued literal or a different
key does not count. The `/dev/` client does not import app assets: its adjustment
amount minimum and reason length are checked against the generated values.

Both clients are scanned for direct numeric `minLength`/`maxLength` values
(including quoted attributes). The unchanged PIN and password attributes, the
client-only worksheet title cap, and the checked dev reason mirror are allowed
only at their listed sites. The quest age picker’s upper cap and worksheet
numeric limits are client policy; the birthday hint uses the household date.
This is a source guard, not a general check of computed JavaScript bounds.
