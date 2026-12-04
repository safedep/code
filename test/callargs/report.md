# Call argument numbers

Runs of `TestMeasure` and `TestPerf` on 2026-12-03 (baseline) and 2026-12-04
(result), on the corpus of
`pins.txt`. `README.md` says how to run them and what each outcome means.

## Machine

| Item | Value |
| --- | --- |
| Cores | 4 (`nproc`) |
| CPU | `Intel(R) Xeon(R) Processor @ 2.30GHz` (a virtual machine) |
| Memory | 15 GiB |
| OS | Linux 6.18, amd64 |
| Go | go1.25.1 linux/amd64 |

## Corpus

| Language | Repositories | Files | Labelled sites |
| --- | --- | --- | --- |
| Go | smallstep/certificates, caddyserver/caddy, go-acme/lego, FiloSottile/mkcert, cloudflare/cfssl, dexidp/dex, golang-jwt/jwt, minio/minio | 4,124 | 364 |
| Python | paramiko, certbot, pyjwt, ansible-collections/community.crypto, mitmproxy, authlib, python-jose, django | 4,552 | 125 |
| JavaScript, TypeScript | node-jsonwebtoken, panva/jose, uptime-kuma, parse-server, nodemailer, feathers, expressjs/session, next-auth | 2,340 | 187 |
| Java | jjwt, apache/shiro, spring-security, commons-codec, auth0/java-jwt, apache/tomcat, netty | 13,011 | 197 |

608 of the 873 sites are in test files. Test code calls the crypto APIs in
the same way as product code.

## Baseline

The call graph at `344772a`.

```
language pattern                             | sites | right        | noisy | wrong        |  miss
ALL TOTAL                                    |   873 |   422  48.3% |    83 |    57   6.5% |   311
go TOTAL                                     |   364 |   109  29.9% |     0 |    52  14.3% |   203
go field/direct/call                         |     5 |     0   0.0% |     0 |     0   0.0% |     5
go field/direct/literal                      |    34 |     0   0.0% |     0 |     0   0.0% |    34
go field/direct/qualified                    |    41 |     0   0.0% |     0 |     0   0.0% |    41
go field/local/call                          |     1 |     0   0.0% |     0 |     0   0.0% |     1
go pos/direct/call                           |   120 |     0   0.0% |     0 |     0   0.0% |   120
go pos/direct/literal                        |   109 |   109 100.0% |     0 |     0   0.0% |     0
go pos/direct/qualified                      |    52 |     0   0.0% |     0 |    52 100.0% |     0
go pos/local/call                            |     1 |     0   0.0% |     0 |     0   0.0% |     1
go pos/local/literal                         |     1 |     0   0.0% |     0 |     0   0.0% |     1
java TOTAL                                   |   197 |   150  76.1% |    14 |     5   2.5% |    28
java pos/direct/call                         |     1 |     0   0.0% |     0 |     0   0.0% |     1
java pos/direct/literal                      |   151 |   138  91.4% |     0 |     4   2.6% |     9
java pos/direct/qualified                    |    14 |     0   0.0% |    14 |     0   0.0% |     0
java pos/file/call                           |     1 |     0   0.0% |     0 |     0   0.0% |     1
java pos/file/literal                        |    11 |    11 100.0% |     0 |     0   0.0% |     0
java pos/local/literal                       |     2 |     1  50.0% |     0 |     1  50.0% |     0
java recv/local/type                         |    17 |     0   0.0% |     0 |     0   0.0% |    17
js TOTAL                                     |   187 |   110  58.8% |     0 |     0   0.0% |    77
js pos/direct/literal                        |   108 |   108 100.0% |     0 |     0   0.0% |     0
js pos/file/literal                          |     1 |     1 100.0% |     0 |     0   0.0% |     0
js pos/local/literal                         |     1 |     1 100.0% |     0 |     0   0.0% |     0
js prop(literal)/direct/literal              |    67 |     0   0.0% |     0 |     0   0.0% |    67
js prop(literal)/local/literal               |     3 |     0   0.0% |     0 |     0   0.0% |     3
js prop(var-local)/direct/literal            |     7 |     0   0.0% |     0 |     0   0.0% |     7
python TOTAL                                 |   125 |    53  42.4% |    69 |     0   0.0% |     3
python kw/direct/call                        |     2 |     0   0.0% |     2 |     0   0.0% |     0
python kw/direct/literal                     |    64 |     0   0.0% |    63 |     0   0.0% |     1
python kw/direct/qualified                   |     2 |     0   0.0% |     2 |     0   0.0% |     0
python kw/file/literal                       |     2 |     0   0.0% |     2 |     0   0.0% |     0
python kw/local/call                         |     1 |     0   0.0% |     0 |     0   0.0% |     1
python pos/direct/call                       |    43 |    43 100.0% |     0 |     0   0.0% |     0
python pos/direct/literal                    |     7 |     7 100.0% |     0 |     0   0.0% |     0
python pos/direct/qualified                  |     3 |     3 100.0% |     0 |     0   0.0% |     0
python pos/local/call                        |     1 |     0   0.0% |     0 |     0   0.0% |     1
```

The causes of the gaps:

| Gap | Sites |
| --- | --- |
| A Go call result as an argument, as `ecdsa.GenerateKey(elliptic.P256(), r)`, has no value | 121 missing |
| A field of a Go composite literal, as `tls.Config{MinVersion: ...}`, has no call reference | 81 missing |
| A property of a JavaScript or TypeScript options object has no value | 77 missing |
| A Python keyword argument also holds its name as a value | 69 noisy |
| A Go qualified name gives its package, as `crypto//rand` for `rand.Reader` | 52 wrong |
| A Java receiver gives no declared type, as `KeyPairGenerator` for `g.initialize(2048)` | 17 missing |
| A Java qualified constant, as `Constants.TLS`, gives two names of the file | 14 noisy |
| The first call of a Java chain gets the arguments of the last call | 9 missing, 5 wrong |
| A Go name that `:=`, `var` or `const` sets has no value | 2 missing |

### Performance

Three runs of `TestPerf`. The build time is the sum of the four languages.

| Run | Go | Python | JS and TS | Java | Build | Go allocations |
| --- | --- | --- | --- | --- | --- | --- |
| 1 | 10.1 s | 10.7 s | 9.3 s | 17.6 s | 47.7 s | 10,576 MiB |
| 2 | 9.8 s | 10.2 s | 9.2 s | 17.1 s | 46.3 s | 10,578 MiB |
| 3 | 9.7 s | 10.1 s | 9.4 s | 17.5 s | 46.7 s | 10,576 MiB |

The median build time is 46.7 s. Truncated files: Go 3, Python 17,
JavaScript and TypeScript 59, Java 14.

```
go     files=4124  truncated=3  MiB=29.9 nodes=194390 refs=298433 args=421356 values=400121
python files=4552  truncated=17 MiB=29.9 nodes=240936 refs=311724 args=370387 values=415375
js     files=2340  truncated=59 MiB=15.5 nodes=62947  refs=173490 args=203963 values=188092
java   files=13011 truncated=14 MiB=87.6 nodes=698817 refs=772512 args=645269 values=632331
```

## Result

The call graph at `8555391`, the branch head. The API and its limits are in
[docs/callgraph-arguments.md](../../docs/callgraph-arguments.md).

```
language pattern                             | sites | right        | noisy | wrong        |  miss
ALL TOTAL                                    |   873 |   862  98.7% |     3 |     0   0.0% |     8
go TOTAL                                     |   364 |   360  98.9% |     0 |     0   0.0% |     4
go field/direct/call                         |     5 |     1  20.0% |     0 |     0   0.0% |     4
go field/direct/literal                      |    34 |    34 100.0% |     0 |     0   0.0% |     0
go field/direct/qualified                    |    41 |    41 100.0% |     0 |     0   0.0% |     0
go field/local/call                          |     1 |     1 100.0% |     0 |     0   0.0% |     0
go pos/direct/call                           |   120 |   120 100.0% |     0 |     0   0.0% |     0
go pos/direct/literal                        |   109 |   109 100.0% |     0 |     0   0.0% |     0
go pos/direct/qualified                      |    52 |    52 100.0% |     0 |     0   0.0% |     0
go pos/local/call                            |     1 |     1 100.0% |     0 |     0   0.0% |     0
go pos/local/literal                         |     1 |     1 100.0% |     0 |     0   0.0% |     0
java TOTAL                                   |   197 |   194  98.5% |     1 |     0   0.0% |     2
java pos/direct/call                         |     1 |     0   0.0% |     0 |     0   0.0% |     1
java pos/direct/literal                      |   151 |   151 100.0% |     0 |     0   0.0% |     0
java pos/direct/qualified                    |    14 |    14 100.0% |     0 |     0   0.0% |     0
java pos/file/call                           |     1 |     0   0.0% |     0 |     0   0.0% |     1
java pos/file/literal                        |    11 |    10  90.9% |     1 |     0   0.0% |     0
java pos/local/literal                       |     2 |     2 100.0% |     0 |     0   0.0% |     0
java recv/local/type                         |    17 |    17 100.0% |     0 |     0   0.0% |     0
js TOTAL                                     |   187 |   185  98.9% |     2 |     0   0.0% |     0
js pos/direct/literal                        |   108 |   108 100.0% |     0 |     0   0.0% |     0
js pos/file/literal                          |     1 |     1 100.0% |     0 |     0   0.0% |     0
js pos/local/literal                         |     1 |     1 100.0% |     0 |     0   0.0% |     0
js prop(literal)/direct/literal              |    67 |    67 100.0% |     0 |     0   0.0% |     0
js prop(literal)/local/literal               |     3 |     1  33.3% |     2 |     0   0.0% |     0
js prop(var-local)/direct/literal            |     7 |     7 100.0% |     0 |     0   0.0% |     0
python TOTAL                                 |   125 |   123  98.4% |     0 |     0   0.0% |     2
python kw/direct/call                        |     2 |     2 100.0% |     0 |     0   0.0% |     0
python kw/direct/literal                     |    64 |    64 100.0% |     0 |     0   0.0% |     0
python kw/direct/qualified                   |     2 |     2 100.0% |     0 |     0   0.0% |     0
python kw/file/literal                       |     2 |     2 100.0% |     0 |     0   0.0% |     0
python kw/local/call                         |     1 |     0   0.0% |     0 |     0   0.0% |     1
python pos/direct/call                       |    43 |    43 100.0% |     0 |     0   0.0% |     0
python pos/direct/literal                    |     7 |     7 100.0% |     0 |     0   0.0% |     0
python pos/direct/qualified                  |     3 |     3 100.0% |     0 |     0   0.0% |     0
python pos/local/call                        |     1 |     0   0.0% |     0 |     0   0.0% |     1
```

| Language | Right at the baseline | Right now |
| --- | --- | --- |
| All | 422 of 873, 48.3% | 862 of 873, 98.7% |
| Go | 29.9% | 98.9% |
| Java | 76.1% | 98.5% |
| JavaScript and TypeScript | 58.8% | 98.9% |
| Python | 42.4% | 98.4% |

No site is wrong. The eleven sites that are not right:

| Site | Outcome | Cause |
| --- | --- | --- |
| dex `serve.go` 194 and 589, `MinVersion` and `MaxVersion` | 4 missing | A conversion to a predeclared type, `uint16(x)`, gives no value |
| jjwt `HmacAesAeadAlgorithm.java` 154 | 1 missing | The value is a call on a field, `SIGALG.getJcaName()` |
| netty `SelfSignedCertificate.java` 489 | 1 missing | The value is a field that a call sets, `SystemPropertyUtil.getInt(...)` |
| authlib `test_jwt.py` 176, django `crypto.py` 61 | 2 missing | The value is `getattr(hashlib, name)` |
| netty `SelfSignedCertificate.java` 488 | 1 noisy | The field `algorithm` is `"RSA"`, and a setter of the builder writes `"EC"` or `"RSA"`. Both values are real |
| node-jsonwebtoken `jwt.asymmetric_signing.tests.js` 194 and 204 | 2 noisy | Callbacks of one namespace write the name, `RS256` and `ES256` |

The model gives no value when it cannot know the value: a hidden name, a
write of unknown value, a computed value and an index give none. The
harness labels only literal and simple shapes, so it does not measure these
cases. The unit tests of `plugin/callgraph` hold them.

### Performance at the result

The machine of these runs is slower than the machine of the baseline runs
above, so the table gives both commits on one machine, with no other load.
The budget is the baseline plus 15%.

| Commit | Go | Python | JS and TS | Java | Build | Go allocations |
| --- | --- | --- | --- | --- | --- | --- |
| `b6c3cf7` (baseline), run 1 | 14.1 s | 13.4 s | 13.2 s | 24.1 s | 64.8 s | 10,576 MiB |
| `b6c3cf7` (baseline), run 2 | 13.1 s | 13.2 s | 13.1 s | 23.9 s | 63.3 s | 10,578 MiB |
| `b6c3cf7` (baseline), run 3 | 13.6 s | 14.2 s | 12.9 s | 22.6 s | 63.3 s | 10,576 MiB |
| `8555391`, run 1 | 15.7 s | 13.0 s | 11.9 s | 25.1 s | 65.7 s | 10,571 MiB |
| `8555391`, run 2 | 15.1 s | 12.9 s | 12.6 s | 23.5 s | 64.1 s | 10,565 MiB |
| `8555391`, run 3 | 15.7 s | 12.9 s | 12.3 s | 25.0 s | 65.9 s | 10,570 MiB |

The median build time goes from 63.3 s to 65.7 s (+4%, budget 72.8 s). The Go
build pays for the literal edges and the overlay, and the Java build for the
declared types of the receivers. Truncated files do not change: Go 3, Python
17, JavaScript and TypeScript 59, Java 14.

```
go     files=4124  truncated=3  MiB=29.9 refs=314247 args=456119 values=394884
python files=4552  truncated=17 MiB=29.9 refs=311711 args=369972 values=300013
js     files=2340  truncated=59 MiB=15.5 refs=173490 args=203908 values=137205
java   files=13011 truncated=14 MiB=87.6 refs=772512 args=635035 values=377173
```
