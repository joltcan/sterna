# Extensions and editions

**Status: stage 0 and stage 1 are implemented; the rest is design.** What
exists is the fix of stage 0 and the registration seam of stage 1
([Staged plan](#staged-plan)): a registry that validates a list of extensions
and reports it. No hook exists, so nothing can be called through the registry
and nothing on the air has changed. There are no build tags that select
features, and one shipped program, `cmd/sterna` (the vector generator under
`vectors/` is a second `main`, used only to produce the specification's
vectors).

**The principle, decided.** The default build is legal to run everywhere and
carries no content encryption. What a particular jurisdiction permits beyond
that is added by a separately built edition, never by a setting in the default
build.

**What the mechanism is not.** An extension is Go code compiled into the
binary, and compiled-in code is trusted with the whole process: it can import
the core's other packages, open the sound card or the PTT device, start
goroutines, or exit. The interfaces in this document constrain what the core
hands an honest extension. They are not a sandbox, and nothing here claims to
contain a hostile one. [The honest limit](#the-honest-limit) says what that
leaves open.

**Stage 1 added only this:** a registration seam (the internal package
`internal/ext`, which holds a validated list of extensions), a no-op extension
used by tests (`internal/ext/exttest`), one line in `sterna version` and in
the startup log that lists the extensions a binary was built with, and the
tests that show the default build registers none.
Stage 1 calls no hook, changes nothing on the air and adds no public API.
Everything past stage 1 is a proposal, and every wire-level item is marked
**SPEC PROPOSAL** because [SPEC.md](SPEC.md) does not yet say it.

This document was checked against the source at commit `cd80660`, and the
corrections of a later review were confirmed at `bdf8a02`; no Go source under
`cmd/`, `internal/`, `phy/` or `wire/` differs between the two. Stages 0 and 1
were then written on top of `bdf8a02`: `internal/ext` is new, and
`routedPathOverhead` in `internal/arq` and the `version` command in
`cmd/sterna` changed as those stages say. What this document says about the
rest of the link layer was read before that and was not read again after it,
except for the parts that the requirements on an authentication extension rest
on: those were read again at `88a8de8`.
Function names are cited instead of line numbers so the references survive
edits. What was checked, and what was not, is listed
[at the end](#what-this-was-checked-against).

## Why extensions

sterna is meant to be useful everywhere, and the rules for amateur radio differ
by country. The default build is therefore meant to be legal to run
everywhere: it leaves out whatever is permitted in one country and forbidden in
another, content encryption being the obvious case. Such a thing must be
possible to add without making the default build unlawful anywhere.

The answer is the **edition**: a separately built binary that consists of the
unchanged sterna core plus a list of extensions, and that carries its own name.

## Goals

- **An edition is visible.** It has its own binary name and reports its
  extensions every time it starts and whenever it is asked for its version.
- **An honest extension is handed nothing with which to break the rules the
  core enforces.** See [Invariants](#invariants-and-what-holds-them). A
  dishonest one is compiled-in code and is not contained by an interface.
- **No external dependencies in the core.** `go build ./cmd/sterna` keeps
  working on a fresh machine with only the Go toolchain installed.
- **No new commitment in `wire` or `phy` before stage 3, and then only the
  assignments listed under [Negotiation](#negotiation-on-the-wire).**
  Extensions use numbers the wire format already reserves wherever they exist.
  Where none exists, the new number is named there as a commitment the
  specification is asked to make.
- **Old stations keep working.** A station built before any of this either
  talks to a newer one normally or is refused with a stated reason. It is never
  handed data it will misread.
- **The default build is unchanged on the air.** With no extensions registered,
  every transmitted frame is byte for byte what it is today.

## Non-goals

- **Application plugins inside the process.** Applications already have an
  interface: the [host interface](TNC.md). Loading application code into the
  modem would give it the power to transmit, and it gains nothing a client on
  the host interface does not have.
- **Extension-defined frame types, flags or extension numbers.** A version 1
  station does not act on a frame type it does not implement (the codec ignores
  the optional range and refuses the critical range, and the link layer
  transmits nothing for either), and a relay cannot carry one because it must
  decode a frame to repeat it. So an extension brings at most an identifier
  inside a field the specification defines.
- **Loading code at run time.** Go's `plugin` package does not exist on Windows
  and requires the plugin and the program to be built by the identical
  toolchain. Extensions are compiled in.
- **New audio backends, PTT drivers or waveforms as extensions.** These are
  closed lists on purpose. A PTT driver must sit behind the transmit guard, and
  `phy` is a public commitment of its own.
- **Registration from `init()`.** A global registry filled by import side
  effects is order-dependent and invisible in tests. The list of extensions is
  an explicit argument.

## Invariants and what holds them

Each row is a rule the core keeps, and the mechanism that keeps it against an
extension that uses only what it is handed. "By interface" means the core never
hands an extension anything through which it could break the rule. It does not
mean the extension could not reach the same thing another way; that is the
subject of [The honest limit](#the-honest-limit). The test identifiers refer to
[Tests](#tests).

| Invariant | How it is enforced | Test |
|---|---|---|
| A bad decode is silent, never wrong | Hooks run only after the core has decoded and accepted a frame. An authentication check can only reject. A tag that fails drops the frame before it counts as heard from the peer: nothing delivered, nothing acknowledged, nothing transmitted. A payload transform that fails ends the session before the chunk is delivered or acknowledged. | T5, T6, T7 |
| A hook failure ends with the transmitter unkeyed | No hook is started, and none is waited for, while the transmitter is keyed. On the ordinary path the radio modulates, waits for a clear channel and only then keys (`sendBatch` in `internal/radio`), so a hook that fails while the core waits for it has failed before the carrier exists. A hook abandoned at its deadline is the exception to "not running": it may still be running during a later transmission, the closing identification included, on its helper goroutine, with the recovery still around it and holding only copies, so a panic there after the core has stopped waiting ends nothing. `SendBatchAfterWait` builds its frames after carrier sense and before keying; it serves the relay and the probe, neither of which is hooked, and no hook or observation may ever be called from a build callback. A panic in a hook is recovered on the goroutine the core runs the hook on, ends the session and disables that extension; a disabled extension never means a silent fall-back to clear ([below](#when-an-extension-has-been-disabled)). That recovery is new machinery: no non-test code recovers a panic today. The transmit guard (`ptt.NewGuarded`) stays as the backstop inside the process. | T9, T14, T19 |
| A hook cannot delay identification | Every call into an extension made from the link layer's goroutine runs on a helper goroutine under a deadline: `KeyID`, which is called while a `CONNECT` is built and before any session exists, as well as `Begin`, `Tag`, `Verify`, `Outbound`, `Inbound` and `Close`. `SuiteID`, `TagLen`, `TransformID` and `Info` are never called there: they are read once when the set is validated, and the link layer uses the stored values. The link layer is one goroutine: the run loop's `select` handles received frames, host requests and the identification ticker, so a call that never returned would stop the timed identification and the closing one owed after a transmission. A call that overruns ends the session or the call being placed, the closing identification is sent if one is owed, and the extension is disabled; the core then makes no further call to that extension, `Close` included. A monitor has a goroutine and a bounded queue of its own and cannot delay anything. | T19 |
| Carrier sense is never bypassed | By interface. Carrier sense lives inside the radio's transmit path. No extension interface reads or sets it, and no extension interface has a call that starts a transmission. An extension that imports the radio or opens the device itself is outside this row; T18 is the gate for that. | T3, T18 |
| Nothing new reaches a station that did not ask for it | A selection is only ever sent in answer to an offer, so the station that receives one is a station that implements it. `FlagAuth` is sent only on or after the selecting `CONNACK`, and only to the station whose offer it answers; transformed payload only after the selection. | T6 |
| Station identification stays in clear and unconditional | No hook tags or transforms an identification frame (`TypeID`), a general call, a probe or a `CONNECT`. The only extension-supplied octets on a `CONNECT` are the `ExtKeyID` value (1 to 16 octets, length checked by the core) and the suite and transform identifiers. Callsigns on `CONNECT` and `CONNACK` are never transformed. Authentication appends octets and cannot change any. | T4 |
| The core contains no content encryption | The repository's own code imports no cipher package (a test). The binary named `sterna` registers no extension of the confidentiality kind (a test) and none from outside this repository (the import allowlist: its `main` can import only packages of this checkout and the standard library). The registry refuses a confidentiality extension unless the edition declares it, and under the name `sterna` whatever is declared. | T1, T2, T10 |
| The host interface never claims to be another modem, and says which edition it is | The `VERSION` reply keeps its present form. In an edition its one version token also carries the edition, so an operator or a directory can tell what is on the air; the default build's reply is unchanged. Neither an edition name nor the token may contain `vara`. | T10 |

### The honest limit

The interfaces are a discipline for honest code and a description of what the
core gives away. They do not contain code that sets out to do harm, and three
things follow.

- **Compiled-in code has the whole process.** Until the packages are public, an
  extension must live under this module's path prefix in order to import
  `internal/ext`, and the same rule of Go then lets it import every other
  internal package: in a scratch build, a module under the prefix linked
  against `internal/ptt`, while a module under another path was refused. Such
  code could key the transmitter with no guard, no carrier sense and no
  identification, or simply open the serial or HID device itself. No interface
  prevents that. What the design offers is a gate that review can lean on
  (T18): the conformance kit reads the imports of an extension's packages and
  refuses anything under this module's `internal/` except `internal/ext`, and a
  named list from the standard library (`net`, `os/exec`, `plugin`, `syscall`,
  `unsafe`). It reads the extension's own source, so it is a tripwire and not a
  proof. Placing an extension under the core's path prefix is what removes Go's
  own protection; promotion to a public `ext` package (stage 6) gives it back,
  because an extension outside the prefix cannot import `internal/` at all.
- **The process can die keyed.** Recovering a panic covers only the goroutine
  the core runs a hook on. A goroutine the extension starts and lets panic, a
  fatal runtime error such as a concurrent map write, or a call to `os.Exit`
  ends the process at any moment, including during a transmission. The
  transmit guard is a timer inside the process and dies with it. What is left
  then is the radio's own time-out timer and nothing else, which the README
  already tells every operator to set. This is true of the core's own bugs
  today; an extension adds code that can cause it. An extension should start
  no goroutine of its own, and T18 reports a `go` statement in one.
- **A transform is trusted with the payload, and a tag is opaque.** A
  compressor with a bug delivers wrong bytes, and an extension that calls
  itself compression could encrypt. An authentication suite cannot change the
  octets of a frame, but its tag and its key identifier are octets the core
  cannot interpret, so a suite could carry content in them; they are bounded
  in length for that reason and no other protection is claimed.

What the design does control is where a hook runs, what the core hands it, how
long it may take, what happens when it fails, and that every extension is named
in public each time the binary starts.

## Kinds of extension

| Kind | Where it runs | What it can touch | Number it needs |
|---|---|---|---|
| Application | Out of process, on the host interface (ports 8300 and 8301, and the KISS port, 8302, when it is on) | What any client can: commands and the data stream | None |
| Authentication suite | In process, compiled in | Computes and checks a tag over octets the core chooses. Cannot change the octets of a frame; supplies a bounded tag and a bounded key identifier. | A suite identifier (SPEC PROPOSAL) |
| Compression | In process, compiled in | The data stream of one session | A compression identifier (SPEC PROPOSAL) |
| Confidentiality | In process, compiled in, **editions only** | The data stream of one session | A transform identifier (SPEC PROPOSAL) |
| Monitor | In process, compiled in | Read-only copies of decoded frames | None |

Authentication and confidentiality are deliberately two different interfaces.
An authentication suite is handed a private copy of the covered octets and
returns a tag. It cannot change the octets of a frame, so a suite that ships in
the default build cannot encrypt the payload even by mistake. The tag itself is
opaque, bounded in length, and named in public. Confidentiality is a payload
transform with a declared class, and the binary named `sterna` registers none.

**What the name `sterna` means.** The binary named `sterna` registers no
extension of the confidentiality kind and none from outside this repository.
Authentication is in scope for the core, so an authentication suite, and a
monitor, may later ship in the default build through the registry. So may
compression: the registry accepts all three kinds under the name `sterna`,
because none of them is content encryption. That a compressor is only a
compressor is for review, as [The honest limit](#the-honest-limit) says; the
registry goes by the declared kind and cannot tell. Today no extension
exists, and the default build reports `extensions: none`.

**Out of process today.** An application talks to sterna over the host
interface and needs no change to sterna. Only one command client and one data
connection are attached at a time; a new one displaces the old
([TNC.md](TNC.md#robustness)).

**Out of process later.** A read-only event stream for monitoring programs is a
natural use of the monitor hook: a monitor compiled into the default build
(which the rule above permits) that serves decoded frames on a loopback
address, off unless asked for. It is not designed
here. Note that the existing `-monitor` flag means a receive-only station and
is unrelated.

**Why authentication and transforms are not offered over a socket.** They sit
in the turnaround path of a half-duplex link, their key material would cross a
local socket that has no authentication, and a helper process that dies
mid-session must look exactly like a frame that was not received.

## The Go interfaces

### Placement

| Package | Stage | Contents | Commitment |
|---|---|---|---|
| `internal/ext` | 1 | Interfaces, value types and the validated set. Imports the standard library only: not `wire`, not `phy`, nothing under `internal/`. | None |
| `internal/ext/exttest` | 1 | The no-op extension; later, a conformance kit | None |
| `internal/station` | 1b | The station assembly that lives in `cmd/sterna` today, moved unchanged so that every edition shares one copy of the PTT guard, the monitor interlock and the shutdown order | None |

Internal first, on purpose. `wire` and `phy` are public commitments; a third
public surface should be frozen only after authentication and a transform have
exercised it. The cost of that choice is described under
[How an edition is built](#how-an-edition-is-built-named-and-reported).

### Stage 1: what was built

The listing is `internal/ext/ext.go` with the function bodies and the
unexported helpers left out. The file is the authority; if the two differ,
the file is right.

```go
// Package ext is sterna's extension seam: the types an extension implements
// and the validated list a binary is built with.
//
// It imports the standard library only, and a test holds it to that. The
// rule keeps this package a leaf that says nothing about frames, radios or
// keyers. It does not confine an extension: an extension is Go code compiled
// into the binary and can import whatever the compiler lets it, so what one
// may do is a matter for review, not for this package.
package ext

// Kind says what an extension is, for the operator and for the registry.
type Kind string

const (
	KindAuthentication  Kind = "authentication"
	KindCompression     Kind = "compression"
	KindConfidentiality Kind = "confidentiality"
	KindMonitor         Kind = "monitor"
)

// Info is what an extension says about itself. It is printed by `version`
// and in the startup log. It is never sent on the air and never placed in
// the host interface's VERSION reply.
type Info struct {
	Name    string // one token, [a-z0-9-], 1 to 24 octets
	Version string // one token
	Kind    Kind
}

// Extension is all that stage 1 defines. What an extension can do is found
// by type assertion against the capability interfaces of later stages, the
// pattern the link layer already uses for a transceiver's optional
// capabilities.
//
// Info is called once, by NewSet, and the answer it gave then is the one the
// set keeps (Set.Infos). An extension cannot be validated as one thing and
// reported, or treated, as another by answering differently later.
type Extension interface {
	Info() Info
}

// CoreName is the name of the default build. The licence position of the
// project rests on a binary of this name holding no content encryption, so
// the registry refuses a confidentiality extension under it whatever the
// edition declares.
const CoreName = "sterna"

// Edition names a binary.
type Edition struct {
	// Name is the program name: CoreName for the default build, and for
	// every edition "sterna-" followed by a token that begins with a letter
	// or a digit, [a-z0-9-] and 1 to 24 octets in all. The fixed prefix is
	// what keeps a name such as "sternax" or "sterna0", which reads as the
	// default build in a log line, from being an edition that may declare
	// confidentiality. It may not contain "vara" in any letter case: sterna
	// speaks that modem's host dialect and must never be taken for it.
	//
	// The name is the edition's own claim. Nothing compares it with
	// os.Args[0], so a binary can be renamed on disk; what the registry
	// holds is what the binary says about itself in `version` and the log.
	Name string
	// Version is the core's version in the default build, and is not
	// checked there: it comes from a link-time stamp, and a binary stamped
	// oddly should still start and print what it was given rather than
	// refuse every command. In an edition it is the edition's own, one
	// printable token without "vara", because it is printed on a report
	// line that is read by position.
	Version string
	// Confidentiality must be true for an extension of KindConfidentiality
	// to register, and may not be true in an edition named CoreName. The
	// report carries a note once such an extension is registered.
	Confidentiality bool
}

// Set is a validated, immutable list of extensions. It is built once, from
// an explicit list in a main package: there is no registration from init
// and no package-level registry, so what a binary holds can be read in one
// place in its source.
type Set struct {
	// unexported: the edition, and each extension beside the Info it was
	// validated with
}

// NewSet validates an edition and its extensions. It refuses:
//
//   - an edition name that is malformed, that contains "vara" in any letter
//     case, or that is neither CoreName nor "sterna-" followed by a name
//     beginning with a letter or a digit;
//   - outside CoreName, an edition version that is empty, is not one
//     printable token, or contains "vara";
//   - a nil extension, the nil pointer of an extension type included;
//   - an extension whose name is malformed, repeated, or contains "vara", or
//     whose version is empty or not one printable token;
//   - an unknown Kind;
//   - an extension of KindConfidentiality in an edition that does not
//     declare Confidentiality;
//   - confidentiality of any sort, declared or registered, in an edition
//     named CoreName. The declaration alone is refused, with nothing
//     registered: a default build that says it may encrypt is already wrong.
//
// Authentication, compression and monitor extensions are allowed under
// CoreName: authentication is in scope for the default build, and none of
// the three kinds is content encryption. That an extension is what its kind
// says is for review; the registry cannot tell.
//
// Each extension's Info is called exactly once, here, and the set keeps the
// answer. An Info that panics takes NewSet with it; that is before any audio
// or PTT device is opened, and is not recovered.
//
// NewSet cannot tell where an extension's source lives. That the binary
// named CoreName registers nothing from outside this repository is held by
// the import allowlist (imports_test.go), not here.
func NewSet(ed Edition, exts ...Extension) (*Set, error)

// Edition returns the edition the set was built for.
func (s *Set) Edition() Edition

// All returns the extensions in alphabetical order of name. The slice is a
// copy, so a caller cannot reorder or replace what was validated.
func (s *Set) All() []Extension

// Infos returns what each extension said of itself when the set was
// validated, in the order of All. A later stage that decides anything by an
// extension's name or kind reads it here and does not call Info again: the
// registry's refusals were made on these values and on no others.
func (s *Set) Infos() []Info

// Report returns the lines `version` and the startup log print: one
// "extension: NAME VERSION KIND" line per extension, or the single line
// "extensions: none". An edition other than CoreName is named on an
// "edition: NAME VERSION" line before them, and one that has a
// confidentiality extension registered says so on a note after them, since
// whether that is lawful depends on where the station is and the operator
// is the one who has to know. Every line is built from what NewSet
// validated.
func (s *Set) Report() []string
```

From stage 3 `NewSet` is also to refuse a suite whose tag length is outside
the permitted range, and to read `SuiteID`, `TagLen` and `TransformID` once
and keep them, as it keeps `Info` today.

```go
// Package exttest holds what tests need and no binary links.
package exttest

import "github.com/joltcan/sterna/internal/ext"

// Noop implements ext.Extension and nothing else. It proves registration,
// reporting and refusal. It has no capability interface, so no hook can ever
// call it and it can put nothing on the air.
type Noop struct {
	Name string
	Kind ext.Kind
}

func (n Noop) Info() ext.Info {
	return ext.Info{Name: n.Name, Version: "0", Kind: n.Kind}
}
```

### Stage 1b: the entry point (provisional)

```go
// Package station assembles and runs a station: the command line, the audio
// and PTT devices behind the transmit guard, the radio, the link layer and
// the host interface. It is the code cmd/sterna holds today, moved so that
// every edition shares one copy.
package station

import "github.com/joltcan/sterna/internal/ext"

// Policy says what happens when a peer lacks an extension.
type Policy uint8

const (
	// PolicyPrefer uses the extension when the peer has it and says so in
	// the log when the peer has not.
	PolicyPrefer Policy = iota
	// PolicyRequire refuses or leaves a session without it.
	PolicyRequire
)

// Use is one extension and the policy it is registered under.
type Use struct {
	Ext    ext.Extension
	Policy Policy
}

func Prefer(e ext.Extension) Use  { return Use{Ext: e, Policy: PolicyPrefer} }
func Require(e ext.Extension) Use { return Use{Ext: e, Policy: PolicyRequire} }

// Main validates the edition and its extensions with ext.NewSet, then runs
// the command line. A refused set exits non-zero before any audio or PTT
// device is opened. A confidentiality extension registered with Prefer is
// refused. Main does not return.
func Main(ed ext.Edition, uses ...Use)
```

### Later stages: provisional

These are written out so they can be criticised, not because they are settled.
Each is added to `internal/ext` in the stage named.

```go
// ---- Stage 2: monitors ----------------------------------------------------

// Direction says which way a frame went on the air.
type Direction uint8

const (
	Received Direction = iota
	Transmitted
)

// Observation is a copy of one decoded frame as it was on the air. Nothing
// in it aliases the core's memory. Every string and octet in a received one
// came from a stranger's transmitter: a monitor that prints or forwards it
// must encode it, never write it raw to a line-oriented stream.
type Observation struct {
	At        time.Time
	Dir       Direction
	Type      uint8
	Flags     uint8
	Session   uint32
	Src, Dst  string
	Seq, Ack  uint16
	Payload   []byte
	Protected bool // FlagAuth was set: Payload ends in a suite's tag
}

// Monitor observes. Its methods are called from a goroutine the core owns
// for that monitor, fed from a bounded queue. A slow monitor loses
// observations and is told how many; it can never delay a session, an
// acknowledgement, an identification or the transmitter. A panic in either
// method is recovered on that goroutine and disables the monitor.
type Monitor interface {
	Extension
	Observe(o Observation)
	Dropped(n int)
}

// ---- Stage 3: authentication ----------------------------------------------

// SessionInfo describes one session. It is a value: an extension cannot
// reach the session through it. All of it has been on the air in clear.
type SessionInfo struct {
	ID            uint32
	Local, Peer   string
	Caller        bool     // true at the station that sent the CONNECT
	Via           []string // a copy
	CallerNonce   []byte   // ExtNonce of the CONNECT
	AnswererNonce []byte   // ExtNonce of the CONNACK
	Offered       []uint8  // the caller's ExtAuthSuites value, as sent
	KeyID         []byte   // the ExtKeyID the peer sent, or nil
}

// AuthSuite is one authentication suite. It computes and checks a tag over
// octets the core chooses. It is never given a frame it can change, and it
// is never called for an identification frame.
type AuthSuite interface {
	Extension
	// SuiteID is the octet offered in ExtAuthSuites and returned in
	// ExtAuthSuiteSelect.
	SuiteID() uint8
	// TagLen is the trailer length in octets: a constant of the suite, at
	// least 1 and at most the cap NewSet enforces.
	TagLen() int
	// KeyID returns the ExtKeyID value to send to peer, and whether the
	// suite can authenticate a session with that peer at all. ok=false
	// means the suite is neither offered to nor selected for that peer.
	// It is the one call made to an extension while a CONNECT is built, and
	// it is made before any session exists. It tags and transforms nothing;
	// the core checks that the value is 1 to 16 octets and copies it. It
	// runs on the helper under the hook deadline like every other call: an
	// overrun abandons the call being placed and disables the suite.
	KeyID(local, peer string) (keyID []byte, ok bool)
	// Begin starts the suite for one session, once both nonces are known.
	// It runs under the hook deadline too.
	Begin(s SessionInfo) (Authenticator, error)
}

// Authenticator serves one session. The core starts one call at a time,
// each on the helper under a deadline, and waits for it on the link layer's
// goroutine. Once a call has overrun, the core makes no further call to
// this Authenticator or to its suite: not Close, and not Begin for a later
// session. That is what keeps "one call at a time" true, because the
// abandoned call may still be running. An Authenticator whose call was
// abandoned is therefore never closed, and what it holds is released only
// when the process ends. Tag is called once for each frame handed to the
// transmitter, and for no other: sizing a group never calls it, so a suite
// may keep a counter.
type Authenticator interface {
	// Tag appends exactly TagLen octets to dst. dst is a fresh buffer and
	// covered is a private copy of the core's canonical form of the frame:
	// neither aliases the frame that will be sent, so writing to them
	// changes nothing on the air. The core takes exactly TagLen octets of
	// what was appended and discards anything else; a shorter result ends
	// the session.
	Tag(dst []byte, outbound bool, covered []byte) []byte
	// Verify reports whether tag is valid. False drops the frame silently.
	// It cannot make the core accept a frame the core has already refused.
	Verify(outbound bool, covered, tag []byte) bool
	Close()
}

// ---- Stage 5: payload transforms ------------------------------------------

// PayloadTransform acts on the data stream of one session and on nothing
// else. Its Info().Kind is KindCompression or KindConfidentiality, and the
// registry refuses the second outside an edition that declares it.
type PayloadTransform interface {
	Extension
	// TransformID is the octet negotiated on the air.
	TransformID() uint8
	Begin(s SessionInfo) (Stream, error)
}

// Stream is a byte-stream transform. The link layer cuts the stream into
// frames after Outbound and joins them before Inbound, so the two ends see
// different call boundaries: a transform that needs records brings its own
// framing, and Inbound may return nothing until a record is complete.
type Stream interface {
	// Outbound is called once per host write the link layer accepts, before
	// the write is cut into frames. A retransmitted frame therefore carries
	// the same payload octets as its first sending (its header does not:
	// see "Tagged per transmission"). Every call must return output from
	// which the peer can recover all input so far. The output is bounded:
	// more than len(p) plus a fixed allowance per call ends the session,
	// because the output is what the station will spend airtime on.
	Outbound(dst, p []byte) ([]byte, error)
	// Inbound is called once per received chunk, in order, after the core
	// has accepted it and before the host sees anything. An error ends the
	// session; nothing from that chunk is delivered or acknowledged. The
	// output is bounded too: more than a fixed multiple of the chunk ends
	// the session, because delivery to a slow host blocks the goroutine
	// that also identifies. Both calls run under the hook deadline, on
	// copies.
	Inbound(dst, p []byte) ([]byte, error)
	Close()
}
```

### Where the hooks would sit in the link layer

No hook below exists; only the measurement under "Overhead" does, since
stage 0. The rest records what reading the code showed about where each hook
has to go.

- **Encoding has no single choke point today.** Session frames are encoded in
  `frameBytesOn` (which `frameBytes` calls), `encodeSession` and
  `sendAckOrSREJ`; the general call, probes, the relay and some identification
  frames encode on their own. The tag is applied in the first three and nowhere
  else. Identification frames also pass through `frameBytesOn`, so the
  exemption is a test on the frame type inside the hook, not a matter of which
  function is called, and T4 is what holds it.
- **`encodeSession` is also called to size a group.** When the transceiver
  enforces a transmit-time budget or sends by rungs, the group builder encodes
  every candidate `DATA` frame once, measures it and throws it away, then
  encodes again for the air. A tag computed there would be computed for frames
  that are never sent, and would cost a MAC per frame for nothing on a small
  computer. So sizing uses the measured length of the untagged encode plus the
  suite's constant `TagLen`, and `Tag` is called only on the encode that is
  handed to `send`.
- **Three places read the receive channel**: the run loop's `handleIncoming`,
  the wait for a reply in `awaitAny`, and the relay's batcher
  `collectRepeats`, which drains the channel, consumes the frames this station
  is named to repeat and holds the rest for `handleIncoming`. The tag check
  goes in the first two, at the same place: where `authUnread` has stood since
  2026-12-28. That function drops every frame bearing `FlagAuth`, and with a
  suite selected it becomes the check. `forMe` comes before it and has already
  dropped a session frame bearing this station's own mark, and a frame still
  on its way along a route or whose route cannot be read. A `CONNECT` in
  either of those two states is the exception: it passes `forMe` and reaches
  the check. `unknownCritical`, `acksUnsent` and `heard`, the update of the
  peer's liveness, come after it. Placed after `heard`, a forged frame would
  keep a dead session alive. Relayed frames are exempt, so `collectRepeats`
  needs no check. The heard list (`noteHeard`) stays ahead of the check, and
  so does the relay in `handleIncoming`; `awaitAny` never relays.
- **The monitor copy is taken in all three**, or frames the station relays in a
  batch would never be observed.
- **The hook deadline.** Every call into an extension that the link layer
  waits for is waited for on its one goroutine, which is also the goroutine
  that identifies. That is `KeyID` while a `CONNECT` is built, before any
  session exists, and `Begin`, `Tag`, `Verify`, `Outbound`, `Inbound` and
  `Close` afterwards. Each of those calls therefore runs on a helper
  goroutine while the link layer waits with a timer, and the recovery of a
  panic sits on that helper and stays there after the wait is over. The
  constants (`SuiteID`, `TagLen`, `TransformID`, `Info`) are read once when
  the set is validated and are not called from the link layer at all. A call
  that overruns is abandoned: the session ends, or the call being placed is
  given up; the closing identification is sent if one is owed; and the
  extension is disabled. After an overrun the core makes no further call to
  that extension, `Close` included: the abandoned call may still be running,
  and a second call beside it would break the one-call-at-a-time contract.
  The cost is stated plainly: Go cannot stop a goroutine, so a hook that
  never returns leaks one for the life of the process, together with
  whatever it holds, and it may be running while the station transmits. That
  is why every argument to a hook is a copy. The figure for the deadline has
  not been measured on a small computer.
- **The `DISCACK` for a session already closed.** A `DISC` repeated for the
  session just closed is answered again, citing session 0, after the
  per-session state has gone. The disconnecting station is still inside its
  authenticated session and would drop an untagged answer and retry to its
  timeout. So the Authenticator of the last session is kept beside `lastID`
  and `lastPath` until the next session replaces it: the repeated `DISC` is
  verified with it and the re-answered `DISCACK` is tagged with it.
- **Refusal `CONNACK`s are never tagged.** `answerCall` sends them, with
  `ReasonBusy` and the like, to third stations, citing the session identifier
  of the `CONNECT` they refuse (since 2026-12-28; until then, the refuser's
  current session). The receiver shares no suite state with the refuser. The
  `CONNACK` with `ReasonRetryLater` that asks a peer whether it has called
  again, and the `DISC` that answers it, cite the call and not the session
  (SPEC §30.4.4), and are not tagged either.
- **The accepting `CONNACK` is built in two places**: `sendIdentified` when a
  call is first accepted, and `answerCall` when the caller repeats a `CONNECT`
  because the answer was lost. Both must carry the same selection and the same
  nonce.
- **Neither `frameBytesOn` nor `answerCall` takes extensions**, and the caller
  does not read the extensions of a `CONNACK`. Negotiation needs that plumbing.
- **The set of critical extensions a build implements is a package variable**
  (`criticalExtensionsImplemented`, holding only `ExtPath`). It has to become
  per session: `ExtAuthSuiteSelect` is understood only on the answer to a call
  that made an offer.
- **Received data is delivered before the acknowledgement is sent** (the
  `TypeData` case of `dispatch`). A check placed above the link layer could not
  stop a forged frame being acknowledged, which is why the hooks are inside it.
- **Per-session extension state must be started and stopped by the session
  itself.** The connected and disconnected events go through `emit`, which
  drops an event when the host is slow.
- **Overhead.** `chunkLimit` must reserve the tag length for every data frame.
  The path's share is measured since stage 0: `routedPathOverhead` encodes an
  empty `DATA` frame with the session's path and without, and takes the
  difference, as `dataFrameOverhead` in `cmd/sterna` measures the header. The
  tag's share is the suite's constant `TagLen`, the same figure the group
  builder uses, and is added to that; it is not measured by calling `Tag`.

## Negotiation on the wire

**Everything in this section is a SPEC PROPOSAL.** The wire format already
reserves `FlagAuth` (0x80), `ExtAuthSuites` (0x02), `ExtNonce` (0x04),
`ExtKeyID` (0x05), `ExtCompression` (0x0A), `ExtAuthSuiteSelect` (0x83) and the
reasons `ReasonAuthRequired` (0x05) and `ReasonAuthFailed` (0x06). It assigns
them meanings, not layouts, and SPEC §10.10, "Value formats" (Appendix B, Q24),
requires a value format to be specified before any sender emits it. In version
1, `FlagAuth` is never set and nothing is authenticated, and a frame that
bears it is dropped whole (SPEC §10.5.2).

**The new commitments this section asks for**, beyond layouts for numbers that
are already reserved: the registry of suite identifiers and the refusal of
repeated extensions ([Layout rules](#layout-rules), stage 3), the registry of
compression identifiers and of transform identifiers (stage 5), and one new
extension number, 0x0F (stage 5). The last puts a number for content encryption
into the core specification while the core binary carries none. That is a
decision of its own and is listed under [Open questions](#open-questions).

### Authentication

Steps, in order:

1. **Offer.** A caller with a suite usable for this peer adds to its `CONNECT`:
   `ExtAuthSuites` (one octet per suite, in order of preference, 1 to 16
   octets), `ExtNonce` (8 random octets) and optionally `ExtKeyID` (1 to 16
   opaque octets). All three are optional extensions. Every retry of the same
   call carries the same values. A caller with no suite sends today's `CONNECT`
   unchanged.
2. **Select.** An answerer that shares a suite replies with a `CONNACK`
   carrying the critical `ExtAuthSuiteSelect` (exactly one octet, a suite the
   caller offered) and its own `ExtNonce`. That `CONNACK` has `FlagAuth` set
   and ends in the suite's tag, which is the answerer's proof. A re-answer to a
   repeated `CONNECT` repeats the same selection and nonce.
3. **Verify.** The caller checks the tag. From then on every `ACK`, `DATA`,
   `DISC`, `DISCACK` and `SREJ` of that session, in both directions, has
   `FlagAuth` set and ends in a tag. A `DISC` that cites a call instead, to
   say that the call was not this station's (SPEC §30.4.4), is not of the
   session. `NAK` and `MODE` are not generated in version 1 (SPEC §30.13); a
   revision that sends them in a session tags them too.
4. **Never.** `FlagAuth` is never set on an identification frame, a general
   call, a probe, a `CONNECT` or, in this revision, an unconnected datagram
   (a `BEACON`, SPEC §30.15), and never before the selection. A station of
   this revision drops a `BEACON` that bears it, because without a suite it
   cannot tell a trailer from content it would hand to a host.

Details:

- **The trailer** is the last `TagLen` octets of the frame, where the length is
  fixed by the selected suite. The receiver splits it off before reading the
  payload. This is what SPEC §10.5.2 already describes.
- **The trailer and the key identifier are bounded.** The frame layer cannot
  delimit the trailer and the core cannot read it, so a suite could put
  anything there. `NewSet` refuses a suite whose `TagLen` is above a cap, and
  the core refuses an `ExtKeyID` value outside 1 to 16 octets. The figure for
  the cap is not chosen; 64 octets was suggested in review.
- **What the tag covers.** The core builds the covered octets and hands them to
  the suite: a direction octet, both nonces, and the encoded frame from its
  first octet to the end of its payload, with two normalisations. The octet of
  `ExtPath` that records the position along the route is taken as zero, because
  each relay advances it. The unassigned advisory flag bit (0x01) is taken as
  zero, because a decoder clears it; when this was written 0x02 was
  unassigned too, and since 2026-12-28 it is `FlagAnswerer`, the mark of the
  end that sent a session frame (SPEC §30.3), which a relay repeats as it
  arrived and the tag therefore covers. A relay changes nothing else. For
  every frame from the selecting `CONNACK` on, the tag has to depend on the
  `CONNECT` that opened the session as well, which this list did not say until
  a security review of the version 1 link (December 2026) asked for it.
  [What an authentication extension must bind](#what-an-authentication-extension-must-bind)
  gives the reason, the two ways to do it, neither of them chosen, and the
  other requirements.
- **Tagged per transmission.** A retransmitted data frame carries a new
  acknowledgement number and different flags, so its tag is computed each time
  it is sent. That is safe for a message authentication code. It is the reason
  confidentiality is not done per frame in this design.
- **Sequence numbers wrap.** A data frame's sequence number is 16 bits. For
  `DATA`, the covered octets therefore also include a 64-bit count that both
  ends extend from the sequence number, so a frame recorded early in a long
  session cannot be replayed once that number has wrapped. The count covers
  the frame's own number and not the `Ack` a frame carries, which is an
  [open question](#open-questions).
- **Suite identifiers.** 0x00 is never sent. 0x01 to 0xEF are assigned in the
  specification, each with a document giving its key derivation and tag length.
  0xF0 to 0xFF are experimental and never assigned.
- **Receivers get stricter.** A frame with `FlagAuth` that arrives in a session
  with no selected suite is dropped. That half is done and is the rule of
  SPEC §10.5.2 since 2026-12-28: until then such a frame was accepted and its
  trailer delivered to the host as data. In a session with a selected suite,
  a frame of the types listed in step 3 that cites the session without
  `FlagAuth` is dropped likewise, and so is a `DISCACK` without it whatever
  it cites, because a `DISCACK` is matched by address and not by session
  (SPEC §30.10.1); that half waits for a suite.
- **What the stricter rule must not catch.** A refusal `CONNACK` is never
  tagged: it comes from a station that shares no suite with its receiver. The
  `DISCACK` that answers a `DISC` repeated for a session already closed cites
  session 0 and is tagged with the suite state kept from that session. The
  question put to a peer that seems to have called again, and the `DISC` that
  answers it, cite the call and are untagged (SPEC §30.4.4). A `CONNECT`
  repeated because its answer was lost cites the session and is untagged, and
  still has to be answered again. The peer's identification cites the session
  and is untagged, and an idle session lives on it (SPEC §30.8); what it may
  count for is an [open question](#open-questions).
- **A plain `CONNECT` still ends an authenticated session.** A `CONNECT` is
  never tagged, and today a `CONNECT` from the current peer's callsign with a
  new session identifier releases the connected session once the peer has been
  asked and has not answered (`docs/SPEC.md` §30.4.4), so that a peer that
  restarted is not locked out. Neither the question nor the answer is tagged
  either. Under this design a station that sends one with the peer's callsign,
  and keeps the peer's answer from being heard, ends an authenticated session,
  under require as well. Whether such a session should be released only after the new call's
  own authentication succeeds is an [open question](#open-questions); the
  security review asks that it should.
- **A failed tag draws no reply.** No reason code is sent for a frame that may
  be forged.

### What an authentication extension must bind

The requirements in this section come from the report of a security review of
the version 1 link (December 2026), read again against the link as corrected
after it. A requirement, a rule or a limit that the report does not state is
marked *(added here)*. What version 1 does today, and how this design would
meet a requirement, is this document's own account throughout. All of it is
provisional like the rest of the design: it says what a suite and the core
must achieve between them, and where the means is not settled it says so.

The tag and the key behind it must bind each of these. "Version 1 today" is
what a station does without any authentication. Two rows are not met by this
design as it stands: the one on probes, and the one on replies once the
sequence numbers have wrapped.

| What must be bound | The attack it closes | Version 1 today | In this design |
|---|---|---|---|
| Callsigns, both, and the key identifier | A station calls, or answers, under another station's callsign | Open: no callsign is checked. An answer must cite the call's identifier, so a station cannot answer with a `CONNACK` unless it has heard the call's `CONNECT` or the question of SPEC §30.4.4, which cites the call too; but it can still send a call under the called station's callsign and win as a crossed call, where the callsign called sorts before the caller's own (SPEC §30.4.2). | Only through the `CONNECT` and `CONNACK` of the next row, because session frames carry no callsigns. A station answers under its own callsign whatever alias was called (SPEC §30.4.2), so both the callsign called and the one that answers are bound. Where a callsign selects or derives a key it is folded as SPEC §10.12 compares it. |
| The `CONNECT`, whole, and the `CONNACK` | Downgrade: a station between the two removes the stronger suite from the offer, and the tag still verifies under the weaker | Nothing to downgrade: version 1 negotiates nothing (SPEC §30.13) | Missing until this section was written. The nonces alone do not do it. See [below](#the-connect-inside-the-tag). |
| Direction | Reflection: a station's own frame is played back to it and taken for its peer's | Narrowed: `FlagAnswerer` on a session frame says which end sent it, and a station drops its own (SPEC §30.3). It is one bit in clear, so it stops a replay and not a forger who has heard the session. | The direction octet, which also covers the types that do not use the flag |
| Extension block | An optional extension is removed or altered on the way | Open: unknown extensions are kept through decoding (SPEC §10.10.2) and a relay is told to alter nothing but the route position (§10.10.4), but nothing notices one that is gone | Covered as transmitted, with the route position taken as zero |
| Frame type, flags and reason *(added here)* | A tag made for one frame is moved to a frame that says something else | Open | Covered: the encoded frame from its first octet |
| Freshness of the session | A recorded call, its `CONNECT` and its data, is played back whole to the station that answered it | Open towards the answering station, which adds nothing of its own to a session. Towards the caller it fails: the caller draws a new identifier for each call and ignores an answer that cites another (SPEC §30.4.2). | The answerer's nonce, new for every session. A caller's nonce alone is replayed with the call. |
| Probes: a `PONG` to the `PING` it answers, and to the station that answers | Any station answers a `PING` in the name of the station asked, or plays back a `PONG` it has recorded | Open: both cite session 0, and the specification gives them no nonce (SPEC §30.13). | Not met: a probe is outside a session and is never tagged in this revision (step 4 above). See the [open question](#open-questions). |
| Replies, to what they answer | An old `ACK` or `SREJ` of the same session is played back as the answer to a later poll | Narrowed, until the sequence numbers wrap: whatever a conforming receiver has said stays true, because the padding of a `SREJ` is ones (SPEC §30.5.5) and an `Ack` is compared only with frames that have been sent (§30.5.1), and a reply that confirms nothing new is not taken for the answer (§30.5.7). After the wrap *(added here)* the same 16-bit number names a later frame (§30.5.1), and an old reply can confirm frames the peer does not hold. Forging a reply is open to whoever has heard the session. | The tag makes the reply the peer's own. Until the wrap no tie to the poll is needed to keep a false confirmation out; `Seq` on `ACK` and `SREJ` stays unused (SPEC §30.5.4). After it, not met *(added here)*: the 64-bit count is for `DATA` only, so the tag of the old reply still verifies. See the [open question](#open-questions). A `CONNACK` is tied to its call because its tag depends on the `CONNECT`, and a `DISCACK` to its session by the session's keys or nonces, since the repeated one cites 0. |
| Route | A station named in the route rewrites the hop list or `Origin` | Open: a relay is told not to alter a frame (SPEC §10.10.4), and nothing detects one that does | `Origin` and the hop list are in the covered frame. The tags of session frames depend on the route as it stood in the `CONNECT` and `CONNACK`, by one of the two ways [below](#the-connect-inside-the-tag); which is not settled. A relay can still drop a frame; no tag prevents that. |
| Sequence, extended | A data frame recorded early in a long session is played back after the number has wrapped | Within the wrap a repeated data frame is a duplicate and is delivered once (SPEC §30.5.6). After it, open. | The 64-bit count, which covers the frame's own number and not the `Ack` it carries |
| Session (the review names the identifier; the need for the nonces beside it is *added here*) | A frame from one session is used in another, or is sent by a station outside it | Narrowed: the identifier is random and must be cited, and a refusal no longer gives it away (SPEC §30.4.2). It is in clear in every session frame, so it stops only a station that has not heard one. | The identifier is in the covered frame. The caller chooses it and may repeat it, so the nonces are what make the session unique. |
| Teardown | A forged `DISC` ends the session, or a forged `DISCACK` ends the wait for one | Narrowed: a `DISC` must cite the session, or the session closed before it, which is only answered again. A `DISCACK` is matched by address alone (SPEC §30.10.1). | Both are tagged. The other way to end a session, a `CONNECT` in the peer's name, is among the rules below. |

#### The `CONNECT` inside the tag

A `CONNECT` is never tagged, so nothing about it is proved when it arrives. It
is proved afterwards: both ends keep the `CONNECT` and the selecting
`CONNACK`, and every tag depends on them, with everything they carried: the
offer, the nonces, the key identifiers, the callsigns, the route and any other
extension. If anything was changed on the way the two ends hold different
octets and the first tag fails.

- **The same two normalisations apply** *(added here)* as for any covered
  frame: the route position is zero and the unassigned advisory bit is zero.
  Without the first no routed call would verify.
- **A repeated `CONNECT` changes nothing** *(added here)*. The caller sends
  the same values on every retry, so it does not matter which copy was heard.
- **The tag of the selecting `CONNACK`** depends on the `CONNECT` and on that
  `CONNACK` itself. Later tags depend on both.
- **How they depend is not settled.** The two frames can go into the octets
  the core hands to the suite for every tag, which leaves nothing to the
  suite, or into the derivation of the session's key, which `SessionInfo` as
  written does not allow: it carries the offered suites and the peer's key
  identifier and not the frames. Neither costs airtime.
- **It protects the choice between suites, not the presence of one** *(added
  here)*. An offer removed altogether gives a session with no tag to fail.
  Only require resists that.

#### Rules that no tag can replace

- **The caller is not connected until it has proved itself.** The answering
  station has proved itself with its `CONNACK`; the caller has proved nothing.
  Until its first valid tag the answering station must not report the session
  to its host as connected and must not deliver anything. Which frame carries
  that first tag when the caller has no data to send is an
  [open question](#open-questions).
- **A plain `CONNECT` in the peer's name must not end an authenticated
  session** until the new call has itself authenticated. Version 1 narrows
  this and does not close it: it asks the peer first, and takes silence for
  absence (SPEC §30.4.4). How to do it is an
  [open question](#open-questions).
- **A refusal cannot be trusted.** The refusing station may share no suite with
  the caller, so a refusal is not tagged and a forged one still ends a call.
  Version 1 narrows it: a refusal counts only if it cites the call's
  identifier, which a station has to have heard (SPEC §30.4.2). Comparing its
  source with the callsign called is not the remedy *(added here)*, because a
  station called by an alias answers under its own callsign.
- **An unproved session must be short.** A `CONNECT` under any callsign holds
  the station that answers it. Version 1 bounds that by the liveness backstop,
  27 minutes at the reference's defaults (SPEC §30.8), but a frame citing the
  session puts the backstop off, and the forger chose the identifier. The
  answering station needs a bound of its own on a session in which no valid
  tag has been heard. Its length is not chosen.

#### Layout rules

- **Duplicate extensions must be refused.** SPEC §10.10.1 accepts an extension
  type that occurs twice and uses the first. That is harmless while nothing is
  negotiated. With authentication, one implementation could read the first
  offer and another the last, both from octets whose tag verifies. So a
  station that implements authentication must not act on a `CONNECT` or
  `CONNACK` in which one of `ExtAuthSuites`, `ExtAuthSuiteSelect`, `ExtNonce`
  or `ExtKeyID` occurs twice, nor *(added here)* on a frame bearing
  `FlagAuth` in which any type does. This changes §10.10.1 for such stations.
  A version 1 station ignores the optional ones, repeated or not. Whether the
  `CONNECT` is refused with a reason, and which, is not settled.
- **Every value needs a layout first.** The lengths in the steps above are the
  proposal; SPEC Appendix B, Q24, wants them in the specification before
  anything sends them. The review counts five extensions without listing them.
  SPEC §10.10.3 names four for authentication, `ExtAuthSuites`,
  `ExtAuthSuiteSelect`, `ExtKeyID` and `ExtNonce`, and reserves 0x03 beside
  them without a name. If one of the four has a length outside its layout, the
  station treats the frame as it treats one in which that extension occurs
  twice *(added here)*.
- **The selecting `CONNACK` comes before the rule that admits it** *(added
  here)*. It bears `FlagAuth` and arrives when the caller has no suite
  selected, so the rule of SPEC §10.5.2 applied first would drop it. The
  caller has to read the selection from that one frame, check that it was
  offered, and verify the tag before it acts on anything else in the frame.
- **The tag goes after the payload, not in an extension** *(added here)*.
  `FlagAuth` declares a trailer (SPEC §10.5.2), and the extension block is
  itself covered, so a tag inside it would have to be left out of its own
  input. The trailer is split off before the payload is read for any purpose:
  the payload of a `SREJ` is its bitmap. The specification has to say which
  value of the Length field is covered, the one sent, which counts the
  trailer, or the one without it, and that `FlagAuth` is covered as set.
- **What a station without the extension does.** It drops a frame bearing
  `FlagAuth` whole, whatever its type, and transmits nothing: no payload
  delivered, no poll answered, no session opened, closed or kept alive (SPEC
  §10.5.2). A relay still repeats it, on the terms of SPEC §10.10.4. To the
  sender it is silence, not a refusal, so nothing tagged may be sent to a
  station that has neither offered a suite nor selected one *(added here)*.

#### What a tag between the two ends does not reach: the relay

A relay repeats frames for stations it shares no key with. It cannot check a
tag made between two others, so authenticating the ends does nothing to stop a
stranger from using a relay.

Today that is bounded by the relay's own rules (SPEC §10.10.4), not by
anything in the frame. A relay repeats only the types that calls, sessions and
their teardown are made of, never a frame it originated, and only within a
store of transmitter time: in the reference ten minutes keyed, which come back
at one second in ten. Within that store it repeats what any station sends it,
identifications forged in another station's name included. Relaying is off
unless the station is started with `-digipeat`.

The reserved fields have no room for more. `FlagAuth` announces one trailer,
and `ExtAuthSuites` and `ExtAuthSuiteSelect` settle one suite between two
stations. A second tag, for the relay to check, has no reserved place. Whether
it should have one is an [open question](#open-questions), and it is cheapest
to answer before the format is public.

#### Out of scope

Authentication says who sent a frame and that it was not altered. It hides
nothing: payload, callsigns and the negotiation stay readable to anyone
listening. Content encryption is not in the core build; it belongs in a
separately built edition, as a payload transform
([below](#payload-transforms)). Authentication is in scope for the core.

### Payload transforms

- **Compression.** `ExtCompression` (0x0A), optional, on `CONNECT`: one octet
  per compression identifier offered, in order of preference. On an accepting
  `CONNACK`, and only in answer to an offer: exactly one octet, the identifier
  selected. Absent means no compression.
- **Confidentiality.** A new optional extension, proposed number 0x0F and
  working name `ExtContentTransform`, used the same way: offered on `CONNECT`,
  selected on `CONNACK`. 0x0F is unassigned in SPEC §10.10.3 today. It is a
  separate extension from compression so that any station listening can tell
  from the type alone that a session's content is not readable.
- **Scope.** A selected transform applies to the data stream of that session
  from its first `DATA` frame. Callsigns, every other frame type and the
  negotiation itself stay in clear. When both are selected, the stream is
  compressed first.
- **No per-frame cost.** A transform runs before the stream is cut into frames,
  so it adds no octets per frame.

### When the peer lacks the extension

An edition states, per extension, whether it **prefers** it (use it when the
peer has it, say so in the log when the peer has not) or **requires** it.
Confidentiality can only be required: a silent fall-back would send in clear
what the operator believed was protected.

| Situation | On the air | Prefer | Require |
|---|---|---|---|
| A selection reaches a station that made no offer | The frame carries a critical extension that station does not implement, so it is not acted on | Not applicable | Not applicable |
| The answer's tag does not verify | The caller drops it and nothing is sent in reply | The call fails as unanswered | The same |
| We answer; the caller offered nothing, or nothing we have | `CONNACK` without a selection, or a refusal | Plain session, logged | Refused with `ReasonAuthRequired` |
| We call; the answer carries no selection | A version 1 answerer ignores the optional offer and answers normally | Plain session, logged | The caller disconnects and the host is told why |

Each outcome writes one line to the log naming the peer and the extension. The
offer and the selection are in clear, beside clear callsigns, so anyone
listening can see that a session is authenticated or transformed and with which
identifier.

**Prefer is not a guarantee.** The offer is not authenticated, so a third
station that answers first, or removes the offer, produces a plain session.
Only require resists that. Neither policy stops an unauthenticated `CONNECT`
bearing the peer's callsign from ending the session, as described above.

### When an extension has been disabled

A hook that panics or overruns its deadline disables its extension for the rest
of the process. Without a rule, that is a downgrade: if a peer's input can
provoke the failure, a stranger could switch protection off.

- **Registered with require:** the station refuses calls and stops placing
  them, with the reason in the log and to the host, until it is restarted. It
  never falls back to clear. This is the only case for confidentiality.
- **Registered with prefer:** later sessions run plain, and each one says so in
  the log at Error, naming the extension and that it was disabled.

**Why a version 1 station is safe.** It ignores an optional extension it does
not know and carries on; it refuses a `CONNECT` bearing an unknown critical
extension with `ReasonUnsupportedCritical`; and it drops any other frame
bearing one, and any frame at all bearing `FlagAuth`. It never offers, so it
is never sent a selection, `FlagAuth` or transformed payload. A version 1
relay carries every frame of such a session, on the terms on which it carries
anything (SPEC §10.10.4): the frame is of a type that is relayed, the relay
has airtime left for others, and it is not waiting for a reply of its own. It
does not look at the flag, and in a check made for this document its
re-encoding of a frame with `FlagAuth` and a trailer kept the flag and the
payload and changed one octet, which is consistent with the route position.

## How an edition is built, named and reported

The default build, after stage 1b:

```go
package main

import (
	"github.com/joltcan/sterna/internal/ext"
	"github.com/joltcan/sterna/internal/station"
)

func main() { station.Main(ext.Edition{Name: "sterna", Version: buildVersion()}) }
```

`buildVersion` is today's function in `cmd/sterna`, kept: a stamped version
wins, and an unstamped binary falls back on what the toolchain recorded.

An edition is another short `main` in a module of its own. Until the packages
are public, both the edition and its extension packages need an import path
under this module's prefix, because the extension has to import
`internal/ext` to implement it:

```go
package main

import (
	"github.com/joltcan/sterna/editions/sealed/cipher"
	"github.com/joltcan/sterna/internal/ext"
	"github.com/joltcan/sterna/internal/station"
)

var version = "0.1.0"

func main() {
	station.Main(ext.Edition{
		Name: "sterna-sealed", Version: version, Confidentiality: true,
	}, station.Require(cipher.New()))
}
```

- **Where it lives.** In its own repository, with its own dependencies and
  licence. No cipher code enters this repository, and the core `go.mod` keeps
  no `require` block.
- **How it imports `internal/`.** Go applies the internal rule to import paths,
  so a module whose own path begins with this module's path may
  import these packages wherever its source is kept. That was confirmed only in
  a scratch build with a local `replace`. Such an edition is built from a
  checkout with `go build`; it cannot be installed by path with `go install`.
  The same rule lets the edition's packages import every other internal
  package, the PTT driver included, which is the first point of
  [The honest limit](#the-honest-limit). Both are the price of keeping the
  packages internal, and both end when they are promoted (stage 6).
- **The core's version.** In an edition the main module is the edition. The
  scratch build reported the edition's path as the main module and the core
  only as a dependency, at `v0.0.0` with a replacement and with no revision
  for the core. `resolveVersion` reads the main module, so unchanged it would
  put the edition's version on the `sterna ...` line. The station must read
  the core's version from the build information's dependency entry for this
  module whenever this module is not the main one. What that entry holds in a
  build with a real `require` has not been looked at.
- **Name.** The binary is `sterna-NAME`, never `sterna`, and never contains
  `vara`. `NewSet` refuses an edition name of any other form. The name is the
  edition's own claim: nothing compares it with the name the file has on
  disk. An archive, a service or an application bundle takes the same name.
- **`version` output.** The first line is the core's and keeps its form.
  Then the `note:` lines `version` already printed about the build (a 32-bit
  ARM binary on a 64-bit kernel, a macOS build without cgo), if there are
  any. Then the registry's report, always last: the edition, one line per
  extension in alphabetical order, and the edition's own note:

  ```
  sterna 0.1.0 linux/arm64 (binary written 2026-12-27 16:41:50)
  edition: sterna-sealed 0.1.0
  extension: sealed-stream 0.1.0 confidentiality
  note: this build can encrypt message content; check that your licence permits it
  ```

  The default build prints the first line, then whatever `note:` lines it
  printed before, then `extensions: none` as its last line for as long as it
  registers nothing. It has no `edition:` line.
- **Startup log.** The report's lines, joined into one log line, every start.
- **Host interface.** The form of the `VERSION` reply is unchanged: clients
  read it by position, and its version is one token for that reason. In an
  edition that token carries the edition as well, for example
  `sterna FM 0.1.0+sealed` for `sterna-sealed`: the core's version, then the
  part of the edition's name after `sterna-`. The comment at the `VERSION`
  handler already says why: an operator reading the string, or a directory
  listing a node, must be able to tell what is really on the air, and an
  edition that can encrypt must not present itself as plain sterna. A core
  version that already has a `+` part, as an unstamped build's has, takes the
  name after a `.` instead, so the token stays one token. It never contains
  `vara`. The default build's reply is exactly today's.
- **On the air.** Identification is identical to the core's. The only trace of
  an edition is the identifiers in its `CONNECT`.
- **Gates.** Nothing in this repository builds or tests an edition; its own
  repository runs the conformance kit and the core's tests against the core
  version it pins.
- **Lawfulness.** The core staying free of encryption does not make an edition
  lawful where it is used. That is for whoever builds and operates it.

## How the default build shows it has no encryption

1. **An import allowlist (T1).** A test reads the imports of every package of
   the module, test files and the files of other platforms included, and
   fails on one that is neither a package of this checkout nor the standard
   library; of `crypto/` only `crypto/rand`, plus `crypto/sha256` in test
   files. The standard library is not a list of names: it is every import
   path whose first element has no dot, and only `crypto/` is restricted by
   name. An import under this module's path prefix passes only if
   `go list ./...` reported that package in this checkout, because the prefix
   is also where an edition's packages live. The test enumerates packages
   with `go list ./...` instead of walking directories, so a checkout nested
   inside the tree is not read. `crypto/rand` is the only `crypto/` package
   non-test code imports today, for session identifiers and retry timing.
   Other hash, MAC and signature packages are added by name when
   authentication lands. `crypto/aes`, `crypto/cipher`, `crypto/des`,
   `crypto/rc4` and `crypto/tls` are never allowed. The same test holds the
   no-dependency rule: it fails on a `require` or `replace` line in `go.mod`
   and on a Go workspace (`go.work`) being in force, and with it the rule that
   the binary named `sterna` registers nothing from outside this repository.
   It fails, and does not skip, when there is no `go` tool to list the
   packages with.
2. **No confidentiality extension in the registry (T2).** A test runs the
   built binary and requires that no `extension:` line of the confidentiality
   kind is printed. Today the binary prints `extensions: none`, because no
   extension exists, and the test pins that line until a built-in suite or
   monitor replaces it.
3. **A refusing registry (T10).** A confidentiality extension does not register
   unless the edition declares it, and never under the name `sterna`.

What this does not show:

- **Not the contents of the linked binary.** The standard library itself links
  `crypto/cipher` and its AES code into the default binary today (seen with
  `go list -deps ./cmd/sterna` on Go 1.26.1; sterna's own code imports neither). A test on
  the binary's dependency list would fail now and would change with the
  toolchain. The claim is about what sterna's own code imports and calls.
- **Not the absence of a hand-written cipher.** No test can. Review covers it.

## Tests

| ID | Test | Stage |
|---|---|---|
| T1 | Import allowlist over every package `go list ./...` names, test files included | 1 |
| T2 | The default binary prints no confidentiality extension; today, exactly `extensions: none` | 1 |
| T3 | `internal/ext` imports nothing from this module, and nothing in it mentions a frame, a transceiver or a keyer type. This checks what the core hands out, not what an extension imports: that is T18. | 1 |
| T4 | With a counting suite and transform registered on the simulated link, a call, a transfer, a refusal, a general call, a probe and a timed identification produce identification frames byte-identical to a bare session's; the callsigns of the `CONNECT` are unchanged and it differs from a bare one only by the offered extensions; and `Tag`, `Verify`, `Outbound` and `Inbound` were called for none of them | 3 |
| T5 | A `FlagAuth` data frame into a session with no suite yields no data event. In the repository since 2026-12-28, ahead of its stage: `TestAFrameBearingFlagAuthIsDroppedWhole` and `TestAnAcknowledgementBearingFlagAuthConfirmsNothing` in `internal/arq`. | 3 |
| T6 | A peer with version 1 behaviour never receives `FlagAuth`, a selection or transformed payload, under either policy | 3, 5 |
| T7 | One flipped tag bit: no delivery, no state change (the peer's liveness included), nothing transmitted, in `handleIncoming` and in `awaitAny`. A transform that errors: no data event for that chunk, and the session ends. | 3, 5 |
| T8 | Routed session: the tag verifies after one and after two relays, and a relay built without the suite carries the frames | 3 |
| T9 | A hook that panics: the session ends, the keyer records no key-down without a key-up, the extension is reported disabled. After that, an extension registered with require makes the station refuse calls and place none, never run plain; one registered with prefer is reported at Error on every later session. No hook is reached from a `SendBatchAfterWait` build callback. | 2, 3 |
| T10 | Registry refusals: repeated name, malformed name, a name containing `vara`, unknown kind, a nil extension (the nil pointer of an extension type included), an extension version that is empty or more than one token, confidentiality without a declaring edition, confidentiality under the name `sterna` even when declared, the name `sterna` declaring confidentiality with nothing registered, an edition name that is malformed, contains `vara` or is neither `sterna` nor `sterna-NAME`, and an edition version that is empty, more than one token or contains `vara`. Authentication, compression and a monitor under the name `sterna` are accepted, and so is the default build with any version. An extension whose `Info` changes after validation is reported as it was validated. | 1 |
| T11 | Every cell of the table under "When the peer lacks the extension", asserting the log line and the reason | 3 |
| T12 | A re-answered `CONNACK` repeats selection and nonce from both places it is built; a crossed call and a peer restart reset negotiation state. A `DISC` repeated for a closed authenticated session is verified and its `DISCACK` is tagged and accepted; a refusal `CONNACK` is never tagged. The test also records what a plain `CONNECT` bearing the peer's callsign does to an authenticated session, whichever way that open question is settled. | 3 |
| T13 | No encoded frame exceeds the modem's capacity, direct and routed, with and without a tag, compared against the encoded length and not against the helper under test. The stage 0 part, without a tag, is `internal/arq/chunklimit_test.go`. | 0, 3 |
| T14 | A monitor that never returns does not change transfer time on the simulated link and is told what it lost; a monitor that alters its copy changes nothing; frames relayed in a batch are observed; no observation is made from a build callback | 2 |
| T15 | The conformance kit: round trip, truncated input, a tag length that matches `TagLen`. A suite that writes to `covered` or to `dst` beyond its tag, or appends more than `TagLen`, changes nothing on the air. A `TagLen` above the cap and an `ExtKeyID` outside 1 to 16 octets are refused. A transform whose output exceeds the stated bound, in either direction, ends the session. | 3, 5 |
| T16 | The codec fuzz test also compares flags and extensions across decode and re-encode; today it compares type, version, session and payload | 3 |
| T17 | The spec vectors (`go run ./vectors`) are unchanged with no extensions registered | 1 onward |
| T18 | The extension source gate, in the conformance kit and the edition template: the packages of an extension import nothing under this module's `internal/` except `internal/ext`, and none of `net`, `os/exec`, `plugin`, `syscall`, `unsafe`; a `go` statement is reported | 3, 6 |
| T19 | A hook that blocks for ever: the session ends at the deadline, the closing identification is sent, the timed identification is not late, the extension is disabled, and nothing is keyed while the core waits. The same for a `KeyID` that blocks while a `CONNECT` is built and for a `Begin` that blocks: the call is given up, identification is not late, and the suite is disabled. After an overrun no further call reaches that extension, `Close` included. An abandoned hook that panics late, during a transmission, does not end the process. | 3 |
| T20 | The rows and rules under "What an authentication extension must bind", each as the attack it names, except the two rows that section says are not met. Those, a `PONG` that is forged or played back and a reply played back after the sequence numbers have wrapped, are added when their open questions are settled. The rest: a `CONNECT` whose offer, key identifier or route was changed on the way gives no session that either host is told of; a recorded call played back whole opens nothing the host is told of and delivers nothing; a frame with any covered field changed is dropped; a repeated extension type is refused; a caller that never sends a valid tag is let go at the bound; the untagged frames the stricter rule must not catch are acted on as before | 3 |

## Staged plan

0. **A fix that came first, on its own. Done.** A routed session reserved two
   octets too few per data frame: `routedPathOverhead` counted the path
   extension's type, length and value but not the two-octet size of the
   extension block that precedes it. A scratch test at `cd80660` built a
   full-size routed data frame two octets over the modem's capacity, which
   the modem refuses to send. The test of the time,
   `TestChunkLimitReservesTheRoutedPath`, compared `chunkLimit` against the
   helper itself and could not see it; it has been removed.
   `routedPathOverhead` now measures the cost from the encoder, and
   `internal/arq/chunklimit_test.go` is the stage 0 part of T13: it compares
   encoded frames with the modem's capacity, direct and through one and two
   relays. [SPEC.md](SPEC.md) §30.5.2 says the same of a routed sender's
   limit. A tag will be reserved in the same arithmetic.
1. **Registration seam. Done.** `internal/ext` as in "Stage 1" above,
   `internal/ext/exttest.Noop`, the report lines in `sterna version` and the
   startup log, and T1, T2, T3, T10, T17. No hook is called. Nothing is added
   to the link layer. No wire change, no cipher, no public API.

   1b. **Move the station assembly** from `cmd/sterna` into `internal/station`
   as a move and nothing else, with the existing wiring tests passing before
   and after. Separate from stage 1 because it passes through the code that
   holds the PTT guard, the monitor interlock and the shutdown order.
2. **Monitor hook.** Read-only copies from all three readers of the receive
   channel and from the transmit side, the bounded queue, the recovery of a
   panic, T9, T14.
3. **Authentication plumbing.** The specification first. Then the per-session
   critical set, offer and select, the tag on session frames, the hook
   deadline, the stricter receive rule, the first form of the conformance kit
   with its source gate, and T4 to T8, T11 to T13, T15, T16, T18 to T20, with
   T9 extended to session hooks. Exercised with a test-only suite on the
   simulated link; a test-only suite is never transmitted by a radio.
4. **A real authentication suite.** Authentication is in scope for the core, so
   one may ship in the default build through this interface, under the name
   `sterna`; T2 then pins its `extension:` line instead of
   `extensions: none`. A measurement
   comes with it: an offer lengthens the `CONNECT`, which today shares one
   transmission with the identification when the two fit.
5. **Payload transforms and compression.** The specification first. This is
   also where the host command `COMPRESSION`, accepted and not acted on today,
   gets a meaning or keeps none.
6. **Promotion and editions.** Decide whether `ext` and `station` become public
   packages, publish an edition template that carries T18, and add a job that
   builds a sample edition against the working tree, since no existing gate
   would. Promotion is also what gives back Go's own refusal of `internal/`
   imports to an extension.

## Open questions

- **Authenticating what is outside a session.** The general call, probes and
  unconnected datagrams are unauthenticated in this design, and the heard list
  is updated from any frame that decodes. For a datagram the specification
  has reserved the way in without choosing a format (SPEC §30.15.5): no suite
  is negotiated for one, so a datagram bearing `FlagAuth` has to name its
  suite and its key in its own extension block, with the critical
  `ExtAuthSuiteSelect`, which a station without the suite drops. A tag that
  every station can skip and still read the content would instead be an
  optional extension; a one-octet length leaves it 255 octets. For a probe,
  `PING` and `PONG` cite session 0 and version 1 specifies no nonce for them:
  the security review asks that a `PONG` be bound to the `PING` it answers and
  to the station that answers. Otherwise any station can answer, and a
  recorded answer can be played back. How to do it without a session is not
  settled.
- **An unauthenticated `CONNECT` ends an authenticated session.** The security
  review asks that a session with a selected suite be released by a new
  `CONNECT` from the peer's callsign only after that call's own authentication
  succeeds. The present release, which first asks the peer (`docs/SPEC.md`
  §30.4.4), exists so that a peer that restarted is not locked out, and that
  case must keep working. What is open is how. The caller proves itself only
  after it has been answered, so the station would have to answer the new call
  while it still holds the old session. And a peer that comes back without its
  suite could not prove itself at all, and would wait for the liveness
  backstop.
- **A number for content encryption in the core specification.** 0x0F would be
  assigned in a specification whose core binary carries no encryption. The
  alternative is to leave it unassigned and let an edition's own document
  claim it, at the price of a number the specification does not control.
- **The caller's first tag.** The answering station waits for a valid tag
  before it reports a session, but a caller may have nothing to send, and may
  be waiting for the station called to speak first. An `ACK` that acknowledges
  nothing could carry the tag, which is a suggestion made here and not the
  review's. Version 1 ignores an `ACK` nobody is waiting for (SPEC §30.13), and
  one more transmission costs a turnaround on every call. Not settled, and not
  measured.
- **Confidentiality without authentication.** Should a confidentiality
  transform be refused unless an authentication suite is also selected?
- **Critical selection for transforms.** A selection is only sent in answer to
  an offer, so the optional form is enough in principle. A critical form (0x8A,
  0x8F) would also protect against a fault in a station's own negotiation
  state.
- **The figures for the bounds.** The hook deadline, the cap on `TagLen`, the
  allowance on `Outbound`, the multiple on `Inbound` and the time a session
  may stay unproved are part of the design and have no numbers yet. None has
  been measured on a small computer.
- **Host visibility.** Should a client be able to ask which suite and
  transforms protect the current session? The `VERSION` reply cannot carry it;
  a new query would be a sterna addition to the host interface.
- **Liveness of an authenticated session.** An idle session is kept by the
  identification each end sends citing it (SPEC §30.8), and an identification
  is never tagged. If it counts, whoever has heard the session can hold a dead
  one open, as in version 1. If only tagged frames count, a session with
  nothing to send is dropped at the backstop with both stations in it, unless
  something tagged is sent to keep it.
- **Monitor stream.** Whether the out-of-process monitor stream should follow a
  format another modem already publishes, so one monitoring program serves
  both. Not investigated at field level.
- **Nonce length.** 8 octets is the specification's minimum. A suite may want
  more; each octet lengthens the `CONNECT`.
- **Policy.** Is prefer or require fixed by the edition's `main`, taken per
  peer from the suite's key store, or given to the operator as one setting? The
  project prefers fewer settings.
- **Public packages.** When, if ever, `ext` and `station` become commitments
  alongside `wire` and `phy`.
- **Relays.** How should a relay be protected from strangers, beyond the bound
  on its airtime? The security review says that a relay can verify something
  only if the format has a place for a second tag, that the reserved fields
  have none, and that this is to be decided before the format is public. Three
  ways are set side by side here, and none is chosen. The review's report has
  the second and the airtime limit in the first, and not the rest:
  - A policy at the relay needs nothing on the air. The airtime store is one; a
    list of the origins it will carry would be another, which rests on
    callsigns the relay cannot verify.
  - A tag of its own for each hop, which the relay can check, needs the place
    in the format that is not reserved.
  - A relay that carries only sessions it saw open through it has to keep state
    for each of them, which a relay in version 1 does not.
- **Replay inside a session.** The 64-bit count covers the sequence number of
  `DATA`. `ACK`, `SREJ` and `DISC` carry no sequence number of their own.
  - *Until the sequence numbers wrap*, a replayed `ACK` or `SREJ` confirms
    nothing false once the padding of a `SREJ` is ones and an `Ack` is
    compared only with frames that have been sent (SPEC §30.5.1). The security
    review found the first and did not mention the second *(added here)* or
    the wrap. Since then a reply that confirms
    nothing new is not taken for an answer either (SPEC §30.5.5, §30.5.7).
  - *After the wrap this is not closed* *(added here)*. An `Ack` is 16 bits and
    is compared as such (SPEC §30.5.1). An `ACK` or `SREJ` recorded about
    65536 frames earlier has a tag that still verifies, and its numbers then
    name frames of the group now outstanding. It is taken for the answer, and
    frames the peer may not hold are reported delivered. The `Ack` carried by
    a `DATA` frame has the same fault when the station that sent it has sent
    little since: its own number has not wrapped, so the 64-bit count agrees,
    and the frame is a duplicate whose `Ack` is still read, and used when no
    reply to the group comes (SPEC §30.5.4). Extending the `Ack` to a 64-bit
    count in the covered octets, as is done for the sequence number, or ending
    a session before its numbers wrap, might close it. Both are suggestions
    made here and neither has been checked.
  - *A `DISC`* played back after its session draws a `DISCACK` again, within
    the bound of SPEC §30.4.3.
  - *A data frame* played back within the wrap is a duplicate and delivers
    nothing, but one that bears a poll draws a reply, and two duplicates in a
    row step the answering station's rate down (SPEC §30.9.4).

  Whether the last two are worth a counter of their own is not settled.
- **Size accounting on the host interface.** `BUFFER` reports the octets the
  link layer still holds and, when it holds none, the octets the host interface
  has in hand. After compression the first figure counts compressed octets. A
  client that waits for zero is unaffected; one that compares the figure with
  what it wrote is not.
- **The stricter receive rule on its own.** Settled 2026-12-28: a `FlagAuth`
  frame is dropped by a station with no suite selected for its session, which
  in version 1 is every station, and SPEC §10.5.2 and §30.13 say so.
- **Where a suite's document lives.** In the specification, or in the suite's
  own repository with only its number registered here.
- **Whether the first authentication suite ships in the default build**, and
  what its key distribution looks like without adding configuration.

## What this was checked against

Read in the source at `cd80660`:

- `FlagAuth` is defined and accepted by the codec, and the extension numbers
  and the two authentication reasons exist (`wire/frame.go`). No link-layer
  code refers to any of them; outside the codec only the vector generator and
  tests use `ExtNonce`. (Since then the link layer refers to `FlagAuth` in
  two places: `authUnread` drops a frame bearing it, since 2026-12-28, and the
  datagram check in `internal/arq/datagram.go` names it as a reason to drop.)
- SPEC §10.5.2, §10.10.2, §10.10.3, the "FlagAuth: never set" note, and open
  questions Q3 and Q24.
- The "Value formats" paragraph at the end of SPEC §10.10 and the table of
  §10.10.3, in which 0x0F does not appear.
- The link layer: `criticalExtensionsImplemented`, `unknownCritical`, the
  `CONNECT` refusal, the three readers of the receive channel
  (`handleIncoming`, `awaitAny`, `collectRepeats`) and the order of
  `noteHeard`, the relay, `unknownCritical`, `heard` and `dispatch` in them,
  the `TypeData` case, `answerCall`, `sendIdentified`, `frameBytesOn`,
  `encodeSession` and the group builder's sizing pass through it,
  `sendAckOrSREJ`, `chunkLimit`, `routedPathOverhead`, `emit` and `deliver`,
  the caller's handling of a `CONNACK`, and the relay's re-encode.
- The run loop's `select` over received frames, host requests and the
  identification ticker; the `DISC` case's re-answer for the session just
  closed; and the `CONNECT` case's release of a session when the peer calls
  again under a new identifier.
- The host interface's `Session` interface, the `VERSION` string and the
  comment at its handler, the `version` command with its `note:` lines,
  `buildVersion` and `resolveVersion`, the command table, and the order of
  modulate, carrier sense and key-up in the radio on both transmit paths
  (`sendBatch`, `SendBatchAfterWait`).
- Which packages import `crypto/`: `crypto/rand` in the link layer, and
  `crypto/sha256` in four test files of `phy/ofdm`. That the module has two
  `main` packages. That no non-test code under `cmd/` or `internal/` calls the
  built-in `recover`.
- The README's statement that the radio's time-out timer is the only thing
  left when the process dies keyed.
- That nothing under `contrib/`, the `Makefile`, the hooks or the workflows
  depends on `sterna version` printing one line: the scripts run it, print it,
  or take its first line to show the build they ran (they compare the two
  ends by checksum). No test in `cmd/sterna` pinned its output then; since
  stage 1 `TestLdflagsStillStampTheVersion` pins the first line's prefix and
  the last line, `extensions: none`.
- How `BUFFER` is computed (`buffered` in the host interface).

Read in the source at `88a8de8`, for the requirements on an authentication
extension:

- SPEC §10.5, §10.8 to §10.12, §30.2 to §30.4, §30.5.1, §30.5.4 to §30.5.7,
  §30.7, §30.8, §30.9.4, §30.10, §30.13, §30.15.3 to §30.15.5 and Appendix B,
  for what version 1 does today, and `wire/frame.go`.
- In the link layer: `authUnread` and its place in `handleIncoming` and
  `awaitAny`, `forMe`, `unknownCritical`, `heard`, and `repeatOf` and
  `relayed` in the relay; and for replies `acksUnsent`, `applyAck`,
  `notePeerAck`, `foldPeerAck` and the `TypeData` case of `dispatch`.

Run in a scratch copy, not in the repository:

- The two-octet shortfall of stage 0, before the fix. It is no longer a
  scratch result: `internal/arq/chunklimit_test.go` holds the fix in the
  repository.
- A relay's re-encode of a `FlagAuth` frame: flag and payload kept, one octet
  changed.
- An old reply after the wrap, by calling `acksUnsent` and `applyAck` directly
  with the highest number sent set by hand to 4, as it is after 65540 frames,
  and the group 1 to 4 outstanding. An `ACK` with `Ack` 4 passed as
  conforming and confirmed all four; a `SREJ` with `Ack` 0 and the bitmap 0xF1
  confirmed 2, 3 and 4. `notePeerAck` and `foldPeerAck` with an `Ack` of 4
  confirmed all four. Nothing in that says the peer holds them.
- `go list -deps ./cmd/sterna`, for the standard library's own cipher packages.
- A module under this module's path prefix, with a local `replace`, importing
  `internal/ptt`: it built. The same source under another module path was
  refused by the toolchain.
- The build information of that module: the edition is the main module, the
  core is a replaced dependency at `v0.0.0`, and no revision is recorded for
  either (the scratch module was not in a repository).

Not checked, and stated above on that basis:

- That a module under this module's path prefix builds against `internal/`
  when its source is in another repository with a real `require` (only a local
  `replace` was tried).
- That extending the 16-bit sequence number to 64 bits is unambiguous in every
  state of the receive window, or that the same can be done for an `Ack`.
- A replay after the wrap in a whole session: none was run that far.
- That a `CONNECT` lengthened by an offer still shares one transmission with
  the identification on every profile.
- What the build information holds for the core in an edition built with a
  real `require` instead of a local `replace`, and so what the first line of
  `version` can say there.
- Whether any host client or node directory reads the version token of the
  `VERSION` reply more closely than splitting on spaces, and so whether a `+`
  part in it disturbs one.
- Any figure for the hook deadline, the tag cap, the transform bounds or the
  time a session may stay unproved.
- Any of the requirements on an authentication extension in code: no suite
  exists to try them with. Whether the report of a connection can be held
  back from the host until the caller has proved itself, without disturbing
  the clients of the host interface, was not looked at.
- That keeping the last session's Authenticator for the re-answered `DISCACK`
  is sound for a suite that counts frames.
- Every site that emits an identification frame was not enumerated; the rule
  is stated as a principle and T4 is what holds it.
