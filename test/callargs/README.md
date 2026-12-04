# Call argument harness

This directory measures how well `plugin/callgraph` reads the arguments of
crypto call sites in real code: the key size, the curve, the algorithm
string or the mode. It runs on 31 open source repositories at pinned
commits. The repository does not hold the code of the corpus.

The tests have the build tag `callargs`, so `go test ./...` does not run
them.

| File | Content |
| --- | --- |
| `pins.txt` | One line per repository: `<language> <owner/repository> <commit>` |
| `specs_test.go` | The callee patterns of a crypto detection and the slots that it reads |
| `oracle_test.go` | The oracle. It labels the wanted value of each slot from the syntax tree, with no call graph |
| `main_test.go` | `TestSites`, `TestMeasure`, `TestPerf`, and `TestOuterLetOfACallback` for a shape that the corpus does not hold |
| `sites.json` | The ground truth: one entry per labelled slot |
| `report.md` | The numbers of the last run that a person committed |

## Run

```bash
export CALLARGS_CORPUS=$(bash scripts/fetch_callargs_corpus.sh "$(mktemp -d)")
export CALLARGS_OUT=$(mktemp -d)
go test -tags callargs -run 'TestSites|TestMeasure' -count=1 -v ./test/callargs/
go test -tags callargs -run TestPerf -count=3 -timeout 30m -v ./test/callargs/
```

The corpus takes about 670 MB. `TestSites` and `TestMeasure` take about one
minute together. One run of `TestPerf` takes about one minute.

Set `CALLARGS_OUT` to a directory to keep the results. `TestSites` writes
`sites.dynamic.json` to it, `TestMeasure` writes `measure.txt` and
`detail.tsv`, and `TestPerf` appends one block per run to `perf.txt`.

## Sites

A site is one slot of one call site. A slot is one of these kinds:

| Kind | What the detection reads | Example |
| --- | --- | --- |
| `pos` | The argument at a position | `rsa.GenerateKey(r, 2048)`, position 1 |
| `kw` | A keyword argument, or the argument at the position of the parameter | `generate_private_key(key_size=2048)` |
| `prop` | A property of an object argument | `generateKeyPairSync('rsa', { modulusLength: 2048 })` |
| `field` | A field of a Go composite literal | `tls.Config{MinVersion: tls.VersionTLS12}` |
| `recv` | The declared type of a Java receiver, read from `ReceiverTypes` or from a callee that ends in the type and the method | `g.initialize(2048)` after `KeyPairGenerator g` |

The oracle labels a slot when its value is one of these:

- a literal;
- a call or a qualified name whose root name the file does not bind, as
  `elliptic.P256()` or `tls.VersionTLS12`;
- a name that the same function, or the file level, writes exactly one
  time with one of the two shapes above.
- a `let` or a `var` of JavaScript with no value, that exactly one nested
  function writes with one of the shapes above.

Any other slot is dynamic, as a parameter or a field of `self`, and is no
site. `TestSites` writes those slots to `sites.dynamic.json` for a reader.
The repository does not hold that file.

The pattern of a site is `kind/class/shape`. The class says where the value
is: `direct` in the argument, `local` in the function, `file` at file level,
and `outer` for a `let` or a `var` of JavaScript with no value that exactly
one nested function writes, as `opts` in
`let opts; beforeEach(() => { opts = {...} })`. The corpus holds no `outer`
site at a crypto call, so `TestOuterLetOfACallback` labels one in an inline
source.
The shape is `literal`, `call` or `qualified`. A `prop` slot also names how
it reaches the object: `prop(literal)` for an object in the argument, and
`prop(var-local)` for a name that holds it.

The harness skips `.git`, `node_modules`, `vendor`, `dist`, `build`,
`third_party`, `testdata`, `.github` and `*.min.js`.

## Outcomes

`TestMeasure` finds the call reference at the line of each site with the
method of the site, and reads the values of the slot.

| Outcome | Meaning |
| --- | --- |
| `right` | The slot holds the wanted value and no other value |
| `noisy` | The slot holds the wanted value and one or more other values |
| `wrong` | The slot holds a resolved value, and none is the wanted value |
| `missing` | The slot is empty, holds only an unresolved name of the file, or the harness cannot find it |

A `wrong` value gives a false finding in a consumer. A `missing` value gives
no finding.

## Ground truth

`sites.json` is frozen. A change of the call graph cannot move a label,
because the oracle shares no code with the call graph. `TestSites` checks
that the oracle still gives `sites.json` on the corpus. When a change of the
oracle or of `specs_test.go` is deliberate, run it with `-update`, read the
difference, and commit it. `-update` keeps the `reviewed` mark of each site
that stays.

The `reviewed` field of a site names the person who read the label in the
source and agrees with it.
