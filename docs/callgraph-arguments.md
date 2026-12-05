# Call graph arguments

Each edge of a call graph, `callgraph.CallReference`, holds the arguments of its call. A consumer reads
them to find the key size, the curve, the algorithm or the mode of a crypto call, as `2048` in
`rsa.GenerateKey(rand.Reader, 2048)`. This page describes what an argument holds, how to read it, and
where the model stops.

The values come from one file. A value that a parameter, a field of `self` or `this`, a configuration or
another file gives is out of reach. The [project graph](projectgraph.md) links files.

## Arguments

`CallReference.Arguments` is a `[]CallArgument`, one entry for each argument of the call, in the order
of the source.

```go
type CallArgument struct {
	Name       string          // keyword, property key or field; empty for a positional argument
	Values     []ArgumentValue // terminal values of the argument
	Properties []CallArgument  // members of an object or dictionary argument; nil for any other
}

type ArgumentValue struct {
	Namespace string // the value, as 2048, "RSA" or crypto//elliptic//P256
	Literal   bool   // Namespace is the source text of a literal
}
```

- A positional argument keeps its place. `Arguments[i]` is the argument at position `i`.
- A keyword argument of Python or Kotlin stays at the place where the source writes it, and has a `Name`,
  as `key_size` in `generate_private_key(public_exponent=65537, key_size=2048)`. Both languages write
  keyword arguments after the positional ones, so the index of a positional argument does not move.
- A comment in an argument list takes no place. `f(/* salt */ a, b)` has two arguments.
- Parentheses give the value of the expression in them, and a comment in them changes nothing.
  `f((/* size */ bits))` gives the values of `bits`.
- A sequence gives the value of its last item. `f((0, 'md5'))` gives `'md5'`.
- A spread, as `*args`, `**kwargs` or `...x`, takes one place. An argument after it can have another
  position at run time.

### Reading an argument

`FindArgument(arguments, index, name)` returns the argument that a call binds to a parameter: the
argument with the name, or else the positional argument at `index`. A negative index reads by name only.
An empty name reads by index only. A named argument is never returned for an index.

```go
size, ok := callgraph.FindArgument(ref.Arguments, 1, "key_size")
```

This finds `2048` in `generate_private_key(65537, 2048)` and in
`generate_private_key(key_size=2048, public_exponent=65537)`.

`CallArgument.Property(name)` returns the property with the name. A later key of an object replaces an
earlier one, so `Property` returns the last match.

```go
options, _ := callgraph.FindArgument(ref.Arguments, 1, "")
length, ok := options.Property("modulusLength")
```

### Values

`Values` holds the terminal values of the argument:

- a literal, as `2048` or `"RSA"`, with `Literal` set. A minus on a number literal gives the negative
  literal, as `-1`. A unary plus gives the values of its operand, as `4096` for `+4096`;
- a call or a name of an import, as `crypto//elliptic//P256` for `elliptic.P256()` and
  `crypto//rand//Reader` for `rand.Reader`;
- the type of a Go composite literal of an imported type, as `crypto//tls//Config` for
  `&tls.Config{...}`;
- a qualified Java constant, as `org//example//Names//TLS` for `Names.TLS`;
- the values of a local name that the same function or the file sets, as `2048` for `bits` after
  `bits := 2048` in Go. A copy of a name gives the values of that name, as `2048` for `n0` after
  `const bits = 2048; const n0 = bits`;
- the values of each operand of `||`, `&&` and `??` in JavaScript and of `or` and `and` in Python,
  and of each branch of a conditional expression, as `1024` and `2048` for `flag ? 1024 : 2048`. Each
  operand gives the values that it gives as an argument. The condition gives no value;
- in Go, a name that the file does not bind, as `a.go//gen//bits` for a parameter `bits`.

**Empty `Values` means unknown.** The argument has no value that the file can give, or it has more
values than the model keeps. It never means that the value is absent. These give no value:

- an operator that computes a new value, as `!secure`, `~mask`, `^mask`, `-x`, `<-ch`, `1024 * 2`,
  `1 << 11` or `"sha" + "1"`, a string with an interpolation, as `` `md${n}` `` or `f"sha{n}"`, an
  index or a subscript, as `sizes[1]`, and a switch expression of Java;
- a function, as `() => 7`, `function () { ... }`, `lambda: 7` or `() -> 7`. The body of a function is
  not its value;
- a choice with an operand that gives no value, as `flag ? bits : 2048` after `bits /= 4`,
  `weak ? pick() : 'sha256'`, `process.env.ALG || 'sha256'` or `flag ? () => 7 : 2`. The program can
  take that operand;
- a name that a declaration of an inner scope hides, as a parameter, a loop variable, a `with` or
  `catch` target, a lambda parameter or a destructured name of the same name as an outer variable;
- a name that a write of unknown value sets, as `n = pick()`, `n *= 2`, `n++`, `[m] = list`,
  `k, j = load()`, `for (w of list)`, a write of a value that gives no value as an argument, as
  `n = flag ? bits : 2048` or `n0 = bits` after `bits /= 4`, or `h = () => 7`, or, in Go, `fill(&n)`.
  The order of the writes is not modelled, so the name gives no value for every use. In JavaScript and Java, a write in another function to
  a name of an outer namespace or to a field joins its values to the name, as `4096` and `512` for
  `bits` after `let bits = 4096; function never() { bits = 512 }`, and a write of unknown value
  there makes the name give no value.

A consumer must treat empty values as "not known", and must treat two or more values as "one of
these".

### Properties

`Properties` holds the members of an object literal of JavaScript or TypeScript, or of a dictionary of
Python, that the argument is or that a local name in the argument holds, as `modulusLength` in
`generateKeyPairSync('rsa', { modulusLength: 2048 })`. Each property is a `CallArgument` with a `Name`,
its `Values` and its nested `Properties`. `as` and `satisfies` are transparent. A shorthand
`{ modulusLength }` reads the name, and a spread of a local name copies the properties that the name
holds. A spread of an unknown object, and a key that the model cannot name, as a computed key
`[k]: 1`, drop the properties before them, since they can replace them. A write
to a member of the name, as `o.modulusLength = 1024` or `o["alg"] = "none"`, or a write of a value that
is no object, drops the object of the name, and so does a destructuring, a tuple or a loop target, as
`[opts] = options` or `for opts in xs`.

`Properties` is nil for any other argument. An empty object gives an empty slice, which JSON drops.

### Go composite literals

A Go composite literal of an imported type is an edge of kind `literal`:

```go
cfg := &tls.Config{MinVersion: tls.VersionTLS12, InsecureSkipVerify: true}
```

gives an edge to `crypto//tls//Config`. Its site is the type, and each element is an argument: a keyed
element has the field as its `Name`.

```go
version, ok := callgraph.FindArgument(ref.Arguments, -1, "MinVersion")
```

- An element of a slice, an array or a map literal whose type the source elides, as `{MinVersion: 1}` in
  `[]*tls.Config{{MinVersion: 1}}`, is an edge of the element type. Its site is the literal value.
- The file cannot tell a struct type from an imported map or slice type, so a `Name` can be a key
  expression, as `key` in `http.Header{key: v}`.
- A literal of a type of the package adds no edge.
- The value of the literal is the type, so `tls.Listen("tcp", addr, cfg)` has the value
  `crypto//tls//Config` for `cfg`.
- A `literal` edge calls no code. `plugin/indexer` skips it.

### Java receiver types

`CallReference.ReceiverTypes` holds the declared types of the object of a Java call, as
`java//security//KeyPairGenerator` for:

```java
KeyPairGenerator g = KeyPairGenerator.getInstance("RSA");
g.initialize(2048);
```

The callee does not change. It stays `g//initialize`. The types come from a local variable, a parameter,
a field, the variable of an enhanced `for`, a catch parameter, a resource, a lambda parameter, a pattern
variable or a record component. A type that the file imports gets the namespace of its import. Any
other class type keeps its name as the source writes it. `var`, a type parameter, a primitive type and
an array type give no type, and they hide an outer name of the same name.

## Signatures

`SignatureMatcher` matches a `call` condition against the DFS results of a graph. `DfsResultItem` and
`MatchedEvidence` carry the `Kind` of the call and its `Arguments`.

- A `call` condition matches a `literal` edge too, as `crypto/tls/Config` for `tls.Config{}`. A type
  that builds a certificate template, as `x509.Certificate{}`, is a crypto use. The evidence has `Kind`
  `literal`, so a consumer can tell it from a call.
- A Java call with receiver types also matches a condition on the type and the method, as
  `java.security.KeyPairGenerator.initialize` for `g.initialize(2048)`. `DfsResultItem.ReceiverTypes`
  and `MatchedEvidence.ReceiverTypes` hold the types, and `Callee` stays `g//initialize`. A consumer
  that reports the callee should report `<type>//<method>` when `ReceiverTypes` is set. A wildcard
  condition gives each call once.
- An `index` constraint of an argument reads `Arguments[index]`, so it also matches a keyword argument
  at its written place.

## Limits

The build bounds the work for each file. Two kinds of limit exist:

- A limit of the resources records a `Truncation`. `Truncations()` lists the first hit of each kind.
- A limit of the model drops the rest with no record. Ordinary code hits these limits, and a record would
  mark such a file as partial. A dropped value reads as unknown, never as wrong.

| Limit | Value | Past the limit | Record |
| --- | --- | --- | --- |
| Values of one local name, or of one property of a recorded object | 16 | The name or the property gives no value | None |
| Values of one argument or property | 32 | The argument gives no value | None |
| Properties of one object, over all its levels | 256 | The rest is dropped | None |
| Nesting of properties | 3 | Deeper properties are dropped | None |
| Fields of one Go composite literal | 256 | The rest is dropped | None |
| Nesting of overlay scopes | 64 | Names of a deeper function give no overlay value | None |
| Declared types of one Java name | 16 | The name gives no type | None |
| Properties that the arguments of one file hold | 100,000 | The rest is dropped | `local-values` |
| Names of the overlay of one file | 20,000 | The overlay gives no more value | `local-values` |
| Objects of the overlay of one file | 5,000 | The overlay gives no more object | `local-values` |
| Declared Java names of one file | 20,000 | The table gives no more type | `local-values` |

The overlay is a side table of the values of local names. Only argument values read it, so a binding in
it never changes a callee.

`TruncationKind.KeepsEdges()` reports that a limit leaves the edges and the unresolved records whole,
and only argument values are partial. It holds for `TruncationLocalValues`. An index of the edges, as
`plugin/indexer`, can skip such a record. The other kinds, as `nodes` or `depth`, cut edges.

## Known limits

Every language:

- Block scope is not modelled. A name of an inner block shares the key of its function. A
  declaration of a nested block with a value, as `bits := 512` in `if x { ... }`, keeps the values of
  the outer name that it hides, so a use after the block has both.
- A name with two writes has two values. The order of the writes is not modelled, so a use before a
  later write gives the earlier value alone, as `n` in a loop that uses `n` and then sets
  `n = 1024`, or in a deferred function or a closure that runs after the write.
- A write of a name reads only the writes before it of the names in its value. So `n` in
  `const n = flag ? bits : 2048; bits /= 4` gives `4096` and `2048`, and `n0` in
  `const n0 = bits; bits /= 4` gives `4096`.
- An alias of an object, as `o4 = o3`, is not followed: a write to a member of `o4` leaves the object of
  `o3` as it is. A call that changes an object, as `Object.assign(o, ...)`, `o.update(...)` or
  `mutate(o)`, and `delete o.x` leave the properties stale.
- A value from another file, a parameter or a field of the object is out of reach.

Go:

- A type of a dot import, as `PSSOptions{}` after `import . "crypto/rsa"`, and a local alias of an
  imported type, as `Alias{}` after `type Alias = tls.Config`, add no edge.
- A field that a later statement sets, as `c.MinVersion = v` after `c := tls.Config{}`, is no argument.
- A conversion to a predeclared type, as `uint16(x)`, gives no value.
- A parameter of a function literal hides an import of the same name in the whole enclosing function.
- A local that hides an import still gives the import callee as the value of `gen.F[T](x)`.

JavaScript and TypeScript:

- An object gives no property for a computed key, a key with an escape, a method, a spread of a name
  that holds no recorded object, an object in a ternary, in `opts || {}` or in an array,
  `Object.assign`, `<any>{}` of TypeScript, and a use before the
  declaration.
- A shorthand property reads the assignment graph of the file, not the values of local names.
- A `var` that a function declares after its use does not hide the outer name for the use before it.

Python:

- `**kwargs`, `**{...}` and `dict(alg=...)` give no keyword argument or property.
- A name that a comprehension, a local function or class, a `def` or an `import` declares, and a
  `global` or `nonlocal` statement, are not modelled.
- A method reads an attribute of its class body as if it were a name of the method, as `bits` in
  `class C: bits = 512` for a method of `C`.
- A comprehension variable does not hide a module name, as `bits` in
  `[f(key_size=bits) for bits in sizes]`, and a `global` write in a function is not joined to the
  module name.
- A parameter or a loop variable at the top of a module, or of a lambda that shares the scope of its
  outer name, does not hide the outer name.

Java:

- A field of a superclass and a field of another object, as `other.g`, give no receiver type.
- A class of a wildcard import keeps its simple name.
- A write to a static field through the class name, as `N.proto = "SSLv3"`, is not joined to the field.
- A local of a block answers together with the outer name that it hides, so a call can have two
  receiver types. Two declarations of one name in one method or in its overloads share their types.
- In a chain of three or more calls, the arguments of the calls between the first and the last are
  processed twice.

Ruby, PHP and the other shaped languages find the names of parameters with their own code, so the scopes
of the overlay do not cover them.
