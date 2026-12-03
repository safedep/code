//go:build callargs

package callargs

import "regexp"

// slot names the argument that a detection reads at a call site.
type slot struct {
	// Kind is pos, kw, prop, field or recv.
	Kind string `json:"kind"`
	// Index is the position of a pos slot, where -1 is the last argument.
	// For a kw slot it is the position that the parameter takes when the
	// call passes it by position, and -2 when it has none. For a prop slot
	// it is the position of the object.
	Index int `json:"index"`
	// Name is the keyword of a kw slot, the property of a prop slot and the
	// field of a field slot.
	Name string `json:"name,omitempty"`
}

// spec is a callee pattern of a crypto detection and the slots that the
// detection reads. recv lists the declared types of a Java receiver that
// the callee needs.
type spec struct {
	lang   string
	callee *regexp.Regexp
	kind   string
	slots  []slot
	recv   []string
}

func pos(i int) slot               { return slot{Kind: "pos", Index: i} }
func kw(name string, i int) slot   { return slot{Kind: "kw", Index: i, Name: name} }
func prop(i int, name string) slot { return slot{Kind: "prop", Index: i, Name: name} }
func field(name string) slot       { return slot{Kind: "field", Name: name} }

func call(lang, callee string, slots ...slot) spec {
	return spec{lang: lang, callee: regexp.MustCompile(callee), kind: "call", slots: slots}
}

func construct(lang, callee string, slots ...slot) spec {
	return spec{lang: lang, callee: regexp.MustCompile(callee), kind: "new", slots: slots}
}

func literal(lang, callee string, slots ...slot) spec {
	return spec{lang: lang, callee: regexp.MustCompile(callee), kind: "literal", slots: slots}
}

func method(lang, callee string, recv string, slots ...slot) spec {
	s := call(lang, callee, slots...)
	s.recv = []string{recv}
	return s
}

var specs = []spec{
	call("go", `(^|\.)rsa\.GenerateKey$`, pos(1)),
	call("go", `(^|\.)ecdsa\.GenerateKey$`, pos(0)),
	call("go", `(^|\.)elliptic\.GenerateKey$`, pos(0)),
	call("go", `(^|\.)pbkdf2\.Key$`, pos(2), pos(4)),
	call("go", `(^|\.)scrypt\.Key$`, pos(2)),
	call("go", `(^|\.)bcrypt\.GenerateFromPassword$`, pos(1)),
	call("go", `(^|\.)hmac\.New$`, pos(0)),
	call("go", `(^|\.)hkdf\.New$`, pos(0)),
	call("go", `(^|\.)rsa\.(SignPKCS1v15|SignPSS)$`, pos(2)),
	call("go", `(^|\.)rsa\.(VerifyPKCS1v15|VerifyPSS)$`, pos(1)),
	call("go", `(^|\.)jwt\.(NewWithClaims|New)$`, pos(0)),
	literal("go", `^tls\.Config$`, field("MinVersion"), field("MaxVersion"), field("InsecureSkipVerify")),
	literal("go", `^x509\.(Certificate|CertificateRequest)$`, field("SignatureAlgorithm")),

	call("python", `(^|\.)rsa\.generate_private_key$`, kw("key_size", 1), kw("public_exponent", 0)),
	call("python", `(^|\.)dsa\.generate_private_key$`, kw("key_size", 0)),
	call("python", `(^|\.)ec\.generate_private_key$`, kw("curve", 0)),
	call("python", `(^|\.)hashlib\.new$`, kw("name", 0)),
	call("python", `(^|\.)hashlib\.pbkdf2_hmac$`, kw("hash_name", 0), kw("iterations", 3)),
	call("python", `(^|\.)PBKDF2HMAC$`, kw("algorithm", 0), kw("iterations", 3)),
	call("python", `(^|\.)(HKDF|HKDFExpand|ConcatKDFHash|ConcatKDFHMAC|X963KDF)$`, kw("algorithm", 0)),
	call("python", `(^|\.)hmac\.new$`, kw("digestmod", 2)),
	call("python", `(^|\.)hmac\.HMAC$`, kw("algorithm", 1)),
	call("python", `(^|\.)Cipher$`, kw("algorithm", 0), kw("mode", 1)),
	call("python", `(^|\.)RSA\.generate$`, kw("bits", 0)),
	call("python", `(^|\.)(AES|DES|DES3|ARC4|Blowfish)\.new$`, kw("mode", 1)),
	call("python", `(^|\.)jwt\.encode$`, kw("algorithm", -2)),
	call("python", `(^|\.)SSLContext$`, kw("protocol", 0)),
	call("python", `(^|\.)padding\.OAEP$`, kw("algorithm", 1)),
	call("python", `(^|\.)(padding\.)?MGF1$`, kw("algorithm", 0)),
	call("python", `(^|\.)hashes\.Hash$`, kw("algorithm", 0)),
	call("python", `(^|\.)(RSAKey|DSSKey)\.generate$`, kw("bits", 0)),
	call("python", `\.generate_key$`, pos(1)),

	call("js", `(^|\.)(createHash|createHmac|createCipheriv|createDecipheriv|createCipher|createDecipher|createSign|createVerify|createECDH)$`, pos(0)),
	call("js", `(^|\.)(pbkdf2Sync|pbkdf2)$`, pos(2), pos(4)),
	call("js", `(^|\.)(generateKeyPairSync|generateKeyPair)$`, pos(0), prop(1, "modulusLength"), prop(1, "namedCurve")),
	call("js", `(?i)(^|\.)(jwt|jsonwebtoken)\.sign$`, prop(2, "algorithm")),
	call("js", `(^|\.)subtle\.generateKey$`, prop(0, "name"), prop(0, "modulusLength"), prop(0, "namedCurve"), prop(0, "hash"), prop(0, "length")),
	call("js", `(^|\.)subtle\.importKey$`, prop(2, "name"), prop(2, "hash")),
	call("js", `(^|\.)subtle\.(sign|verify|encrypt|decrypt|deriveBits|deriveKey)$`, prop(0, "name"), prop(0, "hash")),
	call("js", `(^|\.)subtle\.digest$`, pos(0)),
	call("js", `(^|\.)bcrypt(js)?\.(hash|hashSync)$`, pos(1)),
	call("js", `(^|\.)bcrypt(js)?\.(genSalt|genSaltSync)$`, pos(0)),
	call("js", `(^|\.)(tls\.createServer|https\.createServer|tls\.connect|tls\.createSecureContext|createSecureContext)$`, prop(0, "minVersion"), prop(0, "secureProtocol"), prop(0, "ciphers")),
	call("js", `(^|\.)rsa\.generateKeyPair$`, prop(0, "bits")),

	call("java", `(^|\.)(MessageDigest|Cipher|Signature|KeyPairGenerator|KeyGenerator|SecretKeyFactory|Mac|KeyFactory|SSLContext|KeyAgreement|AlgorithmParameters)\.getInstance$`, pos(0)),
	method("java", `\.initialize$`, "KeyPairGenerator", pos(0)),
	method("java", `\.init$`, "KeyGenerator", pos(0)),
	construct("java", `(^|\.)PBEKeySpec$`, pos(2), pos(3)),
	construct("java", `(^|\.)SecretKeySpec$`, pos(-1)),
	construct("java", `(^|\.)(ECGenParameterSpec|GCMParameterSpec|RSAKeyGenParameterSpec)$`, pos(0)),
}
