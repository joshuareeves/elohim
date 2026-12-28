# Code quality standard

> **Audience:** developer agents (follow it) and the quality reviewer (enforce it).
> These are the project owner's review rules. Where they conflict with common Go or TypeScript convention, **these rules win**, except where the language or the formatter makes something impossible (see "Decided by the language").
>
> **Severity:** every rule here is a **blocking** finding unless marked *(warning)*.

Many rules are also enforced by tooling (see the last section). The reviewer still checks them, because linters miss cases.

---

## 1. Names: code documents itself

**Descriptive names everywhere.** A reader should know what a name holds without reading its assignment.

- **No single-letter or throwaway names**, including loop variables. The loop variable names what's being iterated. One exception: `x` and `y` for coordinates (pixel positions, as in SVG's own attributes), never for anything else, such as a scale.
  ```go
  // No
  for i := 0; i < len(hosts); i++ { ... }
  for _, h := range hosts { ... }
  // Yes
  for _, host := range hosts { ... }
  for attempt := 1; attempt <= maxAttempts; attempt++ { ... }
  for hostIndex, host := range hosts { ... } // when the index is actually used
  ```
- **No abbreviations**, except this allowlist:
  - `id`;
  - `ctx`, **only** for the generic incoming "caller's context" parameter that a function receives and passes on (accepted like `args` in a C# `Main`);
  - `config` (universally understood);
  - standard initialisms: `URL`, `HTTP`, `IP`, `TLS`, `DNS`, `SSH`, `CA`, `API`, `JSON`, `ID`, `CSP`, `SQL`, `WAL`, `SHA`, `GCM`, `PKI`, `CPU`, `UI`, `TCP`, `OS`, `ZFS`, `QR`. **In Go,** all caps, Go's convention (`hubURL`, `agentID`). **In TypeScript,** camel case (`hubUrl`, `agentId`). A name both languages share, such as a JSON field or a schema property, takes the TypeScript form (`machineId`, `osPointer`).

  Anything else is spelled out: `certificate`, not `cert`; `request`/`response`, not `req`/`resp`; `transaction`, not `tx`; `index`, not `idx`.
- **Camel or Pascal case only, never SCREAMING_CASE or underscores.** Where other code would use SCREAMING_CASE, use Pascal case: in TypeScript, a module-level `const` is Pascal case like a property (`MaximumRetries`, not `MAX_RETRIES`; also lists, patterns, lookup tables, sets and maps of written-out values (`new Set([...])`, `new Map([...])`) and values derived from them), unless it holds a function or a value that involves any other call or `new` (`queryClient`, `properties = defineProps()`, `signal = new AbortController().signal`). A component or class bound to a `const` is Pascal case whatever its value (`PanelHost = defineAsyncComponent(...)`), because Vue resolves a template tag only to a binding of that name. In Go, casing is visibility, so constants follow it. The one underscore allowed is a lone `_`, the throwaway (Go's blank identifier; an unused parameter in TypeScript). Go's own required forms (test and example function names such as `ExampleHub_Run`) are the language's, not ours. Names in `.proto` files follow Protobuf's own style (see "Decided by the language or the formatter").
- **No two capitals in a row** (`parseJson` in TypeScript; Go's all-caps initialisms above are its convention), with one exception: `T` before a generic type parameter, followed by what the type is (`TItem` for a list's items; `TKey` and `TValue` for a map). Interfaces take no `I` prefix (see warts below).
- **Booleans are named as the answer to the question they check:** `found`, `exists`, `isCertificate`, `hasPendingUpdates`, `canRetry`, `channelOpen`. **Go's conventional `ok` is not used.**
  ```go
  // No
  machine, ok := machinesByName[hostname]
  // Yes
  machine, found := machinesByName[hostname]
  certificate, isCertificate := value.(*Certificate)
  update, channelOpen := <-updates
  ```
- **Errors are named after what failed:** `openError`, `enrollError`, `parseError`. **Not `err`** (and never `error`, which would hide Go's built-in type).
  ```go
  if enrollError := agent.Enroll(token); enrollError != nil {
      return fmt.Errorf("enrolling %s: %w", hostname, enrollError)
  }
  ```
- **Contexts that a function creates are named after what they scope:** `timeoutContext`, `shutdownContext`, `requestContext`. Never `context`, which would hide the package. Only the passed-through parameter is `ctx`.
- **Indexes say what they index** when there's more than one loop or the meaning isn't obvious: `hostIndex`, `outletIndex`. A lone, obvious loop may use `index`.
  - **Prefer ranging over values, which needs no index at all:** `for _, value := range values { total += value }`.
  - **No hand-maintained counters beside a `range` loop.** `range` already yields the index: `for hostIndex, host := range hosts`.
  - **Fallback:** when no good name for what's being indexed exists, name the variable after **what the loop is doing**: `for addLoop := range len(values)`.
  - **Labels** (for `break`/`continue` across nested loops) are always named after what the loop does: `scanHosts:`.
- **Method receivers are named after their type, in full:** `func (hub *Hub)`, `func (store *MetricsStore)`. This deliberately overrides Go's one-or-two-letter receiver convention.
- **No warts:**
  - no type in the name (`machinesList`, `nameStr`, `pAgent`);
  - no accessibility markers (`_private`, `m_field`). Go encodes visibility in capitalization;
  - no `I` prefix on interfaces and no `Impl` suffix on implementations.
- **No package stutter** (Go): `agent.Config`, not `agent.AgentConfig`.
- **Readability beats convention.** When a convention makes code harder to read, break it and say why in the review.

## 2. Comments explain why

- **Never restate what the code does.**
  ```go
  // No
  next := current + 1 // add one to current
  // Yes
  next := current + 1 // the UPS API numbers outlets from 1
  ```
- **Inline comments are for reasoning:** a non-obvious constraint, an external quirk, a rejected alternative, a security consideration.
- **Doc comments** (on every exported Go name; TSDoc on exported TypeScript) state the **contract and when to use it**:
  - what it does, in terms of the caller's goal;
  - **when to call it rather than the obvious alternative**;
  - inputs that matter, errors returned, side effects, concurrency safety.

  A doc comment that only rephrases the function's name as a sentence fails review.
  ```go
  // No
  // RenewCertificate renews the certificate.

  // Yes
  // RenewCertificate has the agent generate a new key over the live connection
  // and issues a certificate for it, which the agent presents from its next
  // connection. Call it once two-thirds of the current certificate's lifetime
  // has passed; for a lost or compromised key, issue a new enrollment token
  // instead. Returns ErrAgentOffline if the agent has no live connection.
  ```

## 3. Explicit loops and algorithmic cost

- **Loops are explicit in final code.** Helpers that hide iteration (`slices.Contains`, `slices.IndexFunc`, JS `.filter().map()` chains) are fine while drafting, but final code makes the cost visible.
  - Allowed: a single, standalone helper call where the cost is obvious and it isn't inside another loop (e.g. one `slices.Sort`).
  - **LINQ-style libraries are banned** in Go (e.g. `samber/lo`, enforced by `depguard`).
  - Query builders that run inside the database are exempt: the "loop" happens in the database.
- **Watch the shape of the work:**
  - nested loops that multiply work (accidental cartesian products);
  - several passes over the same data where one pass would do;
  - linear lookups inside a loop where a map would make them constant-time;
  - hidden loops (helpers) inside explicit loops.
- **Be sensible, not clever.** Don't micro-optimize at the cost of readability. The target is "no accidental O(n²)", not hand-tuned algorithms.
- **Preallocate when the size is known:** `make([]Machine, 0, len(rows))`.

## 4. The right collection

Pick the collection for how it's used:

| Need | Go | TypeScript |
|---|---|---|
| Ordered list | slice | array |
| Lookup by key | `map[K]V` | `Map` |
| Membership / uniqueness | `map[T]struct{}` (set) | `Set` |

- **A slice plus a contains-check before every append is a set,** written wrong. Use a map-backed set.
- **A slice of key/value structs that gets scanned for a key is a map,** written wrong.
- The reverse also fails review: a map where order matters, or for a tiny fixed list.

## 5. Nil and null: initialize, then trust

- **Collections are never nil when owned by a struct.** Initialize maps (and slices that are exposed) in the constructor.
  - **Go maps must be initialized:** writing to a nil map panics.
  - **Nil slices are safe** to `len`, `range` and `append`. Don't nil-check a slice before looping over it.
- **No redundant null checks.** Before adding a check, find out whether the value can be nil. If it can't, don't check.
- **Do check what can legitimately be nil:** optional pointers, results of lookups, values from outside the process (agent data, API input, decoded JSON).
- **API JSON uses `[]`, never `null`, for empty collections.** The TypeScript side never null-checks an array.
- **TypeScript:** `strict` mode is on. Don't add optional chaining or `?? []` to values the types say can't be null (`no-unnecessary-condition`).

## 6. Errors are not flow control

- **Never swallow an error.**
  - Go: no `_ = doThing()` and no empty `if saveError != nil {}`. Discarding an error requires a comment stating why it's safe.
  - TypeScript: no empty `catch`. A `catch` that deliberately ignores must say why.
- **`panic`/`recover` (Go) and `throw` (TS) are not control flow.** Panics are for programmer bugs and impossible states only.
- **Wrap errors with context** (Go): `fmt.Errorf("enrolling %s: %w", hostname, enrollError)`. Compare with `errors.Is`/`errors.As`, never by string.
- **Handle an error once:** either handle it, or wrap and return it. Don't log *and* return the same error.

## 7. Clean up what you acquire

- **`defer` the cleanup immediately after a successful acquire,** after the error check:
  ```go
  file, openError := os.Open(path)
  if openError != nil {
      return fmt.Errorf("opening %s: %w", path, openError)
  }
  defer file.Close()
  ```
- **No `defer` inside loops.** It runs when the *function* returns. Move the loop body into its own function.
- **Check `Close()` errors on anything written** (files, uploads). A failed close can mean lost data.
- **HTTP response bodies are always closed.** Database rows are always closed and `rows.Err()` checked.
- **Every goroutine has a defined way to stop** (context cancellation or a closed channel) and an owner that waits for it. Leaked goroutines fail review.
- **Every `context.WithCancel`/`WithTimeout` has its `cancel` called** (usually `defer cancel()`).

## 8. Concurrency

- **`context.Context` is the cancellation token.**
  - It's the first parameter (`ctx`) of anything that does I/O, blocks, or may run long.
  - It's passed through, never replaced with `context.Background()` mid-chain (only at true roots: `main`, top-level schedulers, tests).
  - Long loops check `ctx.Err()`. Blocking waits also `select` on `ctx.Done()`.
- **Shared mutable state is protected.**
  - Guard it with `sync.Mutex`/`sync.RWMutex`, kept next to the data it guards, with a comment naming what it protects.
  - Or don't share: hand data between goroutines over channels.
  - **Go maps are not safe for concurrent writes.** That's a crash, not just corruption.
  - `sync.Map` is only for its documented cases (write-once/read-many keys, disjoint key sets). It's not a general concurrent map.
- **Hold locks briefly.** No I/O, network calls or channel sends while holding a lock.
- **Tests run with the race detector** (`go test -race`, in `task check`).

## 9. Strings

- **Use `fmt.Sprintf` when building a string from values**, for readability (Go has no interpolation). TypeScript uses template literals.
- **Use `strings.Builder` when building in a loop.** No `+=` in loops (same as `StringBuilder` in C#).
- **Use `strings.Join` for lists.**
- A simple `a + b` of two strings is fine.
- Injection (SQL, shell, HTML, paths) is a **security** finding; see [security.md](security.md).

---

## Decided by the language or the formatter

These preferences were considered and **don't apply**, because the language or its formatter decides:

| Preference | Go | TypeScript / Vue |
|---|---|---|
| No braces around one-line bodies | Impossible: braces are mandatory syntax | **Applied:** ESLint `curly: ["error", "multi-or-nest"]` |
| Opening brace on its own line | Impossible: automatic semicolon insertion makes it a compile error | Same line (Prettier has no option for it, and JS-family code uses same-line braces) |
| Ternary operator | Doesn't exist. Use `if`/`else` | Allowed, **never nested** |
| Formatting in general | `gofmt`/`goimports`, non-negotiable | Prettier, project config |

**Protobuf (`.proto` files):** [Protobuf's own style guide](https://protobuf.dev/programming-guides/style/) applies instead of §1's casing: `snake_case` fields, Pascal-case messages, services and RPCs, and enum values in `SCREAMING_SNAKE_CASE` prefixed with the enum's name, with an `_UNSPECIFIED` zero value. Generated Go names are accepted as `protoc-gen-go` writes them (`OsVersion`, not `OSVersion`), also where hand-written code uses them. The abbreviation rule still applies to the words (`certificate_signing_request`, not `csr`).

**Shell and PowerShell scripts:** §1 applies, also where the language's habit differs. Variables and functions are camel case (`hubPin`, `exitCode`, not `hub_pin`), and a heredoc's delimiter is Pascal case. Initialisms are written as in TypeScript (`agentUrl`, `ProcessId`), also in JSON that a script exchanges with Go. Not ours to name: environment variables and commands that exist already (`ELOHIM_AGENT_TOKEN`, `PATH`). PowerShell functions keep its `Verb-Noun` form with an approved verb (`Install-Agent`), and their parameters are Pascal case, as its own are.

---

## Enforced by tooling (part of `task check`)

The reviewer still checks these rules; tooling catches the mechanical cases.

**Go (`golangci-lint`):**

| Linter | What it catches |
|---|---|
| `varnamelen` | Short names (allowlist: `id`, `ctx`) |
| Semgrep (project rules) | `err`, `ok`, `error` or `context` as a declared name (`:=`, `var`, `const`, range, type-switch and `select` variables, parameters), and names that start with `err` as a word (`errRefused`, `err2`) declared inside a function; package-level names that only start with `err` are exempt, which keeps sentinel errors (`var errConnectionSpent = errors.New(...)`); `ctx` declared with `var` or `:=`, or as a struct field, also in anonymous structs (left to review: `ctx` as a range, type-switch or `select` variable, after the first name of a `:=` or among three or more, as a parameter that isn't a context, and as a field of a type other than `context.Context`); abbreviations (a word list in `.semgrep/naming.yml`) in declared Go identifiers. Named results and parameters of interface and function types aren't checked by any of these; review does |
| Semgrep (project rule) | A method receiver whose name isn't the end of its type's name, ignoring case and starting at a word of it (`reader *coreReader` and `schedule *schedule` pass; `cr *coreReader`, `fake *fakeAgent` and `eader *coreReader` fail); unnamed and `_` receivers are exempt |
| Semgrep (project rule) | A search of a slice in a loop, also in a closure in it: `slices.Contains`, `ContainsFunc`, `Index` and `IndexFunc`. Left to review: a function of our own that searches and is called in a loop, the other helpers of `slices` and `maps`, what a loop inside another one ranges over, any loop in a subtest, and all of TypeScript |
| `errcheck`, `errorlint` | Swallowed and mis-compared errors |
| `bodyclose`, `sqlclosecheck`, `rowserrcheck` | Unclosed HTTP bodies and database rows |
| `contextcheck`, `noctx` | Broken context propagation |
| `prealloc` | Missed preallocation |
| `perfsprint` (`concat-loop` only) | A `string` variable built in a loop with `+=` or `text = text + ...`, directly in the loop's body or in an `if`/`else` in it. Left to review: other sums (`text = item + text`, `text = text + item + ","`), struct fields, map and slice elements, named string types, and concatenation in an `else if`, a `switch`, a `select`, a bare block or a closure |
| `revive` (`defer`, `loop` only), `gocritic` (`deferInLoop`) | `defer` in a loop, also when the loop is in a closure (a `test.Run` body). Left to review: a loop in a closure passed as an argument or started with `go`, inside a function literal held by a package-level variable |
| `revive` (`exported`) | Missing doc comments |
| `depguard` | Banned packages (e.g. `samber/lo`); `extensions/` must not import `internal/`; `internal/` must not import `extensions/`, except in tests |
| `gocritic`, `staticcheck`, `gosec` | General correctness and security |
| `golangci-lint` on the Windows build | The same linters with `GOOS=windows`, so `*_windows.go` files are linted (the Linux run can't see them) |
| `go vet` | Includes `lostcancel` |
| `go test -race` | Data races |

**TypeScript (ESLint, strict `typescript-eslint`):**
- `strict` tsconfig;
- `no-unnecessary-condition`, `no-empty`;
- `curly: multi-or-nest`;
- `no-nested-ternary`;
- `naming-convention` (project config, `src/`, `e2e/` and `scripts/`): abbreviations (the Go rule's word list, kept in step by a test, except `stat`, the panel type), two capitals in a row (`machineID`, `IList`; `T` before a type parameter allowed, as in `TItem`), SCREAMING_CASE and underscores (a lone `_` unused parameter allowed), and single letters other than `x` and `y` (including type parameters, properties and type members), in declared names; names an outside format fixes (quoted keys, a short list in `eslint.config.js`, unrenamed destructuring) are exempt, and Vue template-only names are left to review; the names it doesn't reach are checked by the `no-restricted-syntax` selectors below;
- `id-denylist`: variables named `err`;
- `no-restricted-syntax` (project selectors): a module-level `const` (including `<script setup>`'s top level) in camel case instead of Pascal case (`maximumRetries`), unless its value involves a function, or a call or `new` anywhere other than `new Set` or `new Map` of an array literal or a Pascal-case constant; the mirror, such a `const` in Pascal case when its value does involve one (`Client = createClient()`), except a component (`defineComponent`, `defineAsyncComponent`, `defineCustomElement`) or class expression, also inside up to two `as`, `satisfies` or `markRaw` wrappers (other component forms, such as a typed `FunctionalComponent` arrow or an options-object stub, are left to review); and, in the names `naming-convention` doesn't reach (`catch` parameters, parameters of function types and method, call and construct signatures, index-signature keys, mapped-type keys and `infer` types), single letters other than `x` and `y`, abbreviations, two capitals in a row and underscores (`T` before a capital passes on these names; review checks it); and a caught error called only `error`, `exception`, `failure`, `reason` or `thrown`, in a `catch` clause or the function given to `.catch` (the second function given to `.then` is left to review).
