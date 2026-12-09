# Anti-slop provenance

The installed assets came from [dmmulroy/anti-slop at 13909c9](https://github.com/dmmulroy/anti-slop/tree/13909c9e07590f5a85d93c62712259fe14a883f7), under `skills/install-anti-slop/assets/anti-slop/`. The generic entry point is `index.ts`. The upstream MIT license is in `LICENSE`. The installation omits the optional `effect/` entry point and rules because no project uses Effect. The Stylistic implementation and license are under `vendor/eslint-stylistic/`.

Iron Fillet adds an ESM package boundary at `../package.json`. The Reflect rules permit forwarding inside a built-in Proxy trap when the call uses the trap's original parameter bindings. The `testing/` entry point lets negative tests exercise a typed API with malformed inputs. The rule checks static imports and exports, dynamic imports, and literal calls to CommonJS or Node's createRequire loaders.

The no-object-parameters policy permits named, owner-defined identity types where callers may intentionally supply any object. Steel Takeoff transaction origins and gesture identities are examples. These contracts preserve the original reference for observers or identity comparisons.

Local matcher fixes cover grouped optional Reflect calls, non-null wrappers in assertion chains, arrays returned by flat and with, and the scope boundary for nested conditional infer declarations. Array binding lookup uses the shared scope resolver.

Boundary-type matcher fixes:

- `no-known-value-widening` resolves a typed destructured parameter or variable by descending the pattern and its annotation together, keyed on the binding's own identifier (`shared/binding-types.ts`). Upstream compared the pattern's source text with the variable name, so destructured parameters never matched. Members it cannot prove from a local object type, interface, or non-generic alias stay unproven.
- `no-unsafe-dictionary-type` treats a bare reference to an alias as covered by the declaration only when the declaration is itself unsafe. A bare use that relies on a generic default (`Dict<T = unknown>`) now reports, because the declaration is safe as written.
- `require-safety-comment-for-type-assertion` accepts only comments owned by the assertion's statement: comments before the assertion, an expression on the path to it, or the nearest enclosing statement, class member, switch case, or enum member (with its `export` wrapper). Upstream walked past the nearest statement, so a comment on an enclosing function or block waived assertions in nested conditions, and it counted a previous statement's trailing comment. A comment after an opener or operator still introduces the code that follows.

Naming and object-construction matcher fixes:

- `no-shape-in-symbol-names` reports an identifier containing `shape` unless its syntax marks it as owned by something other than the module: object literal and destructuring keys, interface, type literal, and class members, enum members, JSX attribute names, lowercase host element names, the member after the dot of a qualified type name, the path of an `import("module")` type, and the external name of an import or re-export. The check is syntactic and does not resolve symbols. Upstream reported every identifier except a statically accessed member, so it also reported those names, which belong to the wire contract, database column, persisted JSON, Fact Store path, or library that owns them; renaming one is a data change. A shorthand property or destructure (`{ shape }`) still reports its value-side identifier, which a rename satisfies with `shape: layout`; the key is left alone. A `#private` name stays reportable at its declaration and its uses.
- `no-conditional-empty-object-spread` also reports a chained conditional that ends in an empty object, an empty branch wrapped in a type assertion, `satisfies`, or parentheses, and a conditional wrapped in a type or non-null assertion. Upstream compared only the two direct branches. Logical short circuits (`a && { x }`), nullish defaults, array and call spreads, and JSX spread attributes stay unreported.

Module-mocking rule extensions:

- `no-module-mocking` accepts an `allowSpyMode` option (default `false`, the upstream behavior). When `true`, a `vi.mock`, `vi.doMock`, or `jest.mock` call whose only other argument is the object literal `{ spy: true }` is allowed, because spy mode keeps the original implementation and only records calls. A factory, a missing second argument, `spy: false`, a computed or spread option, or extra arguments still report.
- The rule also reports `vi.spyOn(X, ...)` and `jest.spyOn(X, ...)` when `X` (or `X.default`) is bound by `import * as X` in the same file, because patching a module namespace replaces the module's exports as a module mock does, and `vi.resetModules()` and `jest.resetModules()`, which exist to re-import a module under a different mock or environment. Upstream reported neither. `vi.stubEnv` stays allowed: it configures the environment, not a module.

Named-decoder allowlist:

- `no-unknown-parameters` accepts a `decoders` option (`{ decoders: string[] }`, default `[]`; upstream has no options). A function whose own name is listed may declare `unknown` parameters. The name is the function's identifier, the variable it is assigned to, its object, class or interface member key, or the variable, interface member or class property its function type annotates. The `cause` and type-predicate exemptions are unchanged, `no-unknown-returns` still bans `unknown` returns, and a function that is not listed reports as before.
- The rule reports a stale entry at the start of the file: a listed name that exempted no `unknown` parameter in that file. Oxlint resolves options per file, so scope each entry to the file that holds the decoder with an `overrides` entry (`files` naming that file) and leave the project-wide list empty. A list outside `overrides` reports as stale in every file that does not hold its names.
- `scripts/check-suppressions.mjs` budgets every entry, with the `overrides` that turn a rule off, so neither can grow without a baseline change a reviewer sees. The fixtures are in `webapp/scripts/oxlint-policy.test.ts`.
