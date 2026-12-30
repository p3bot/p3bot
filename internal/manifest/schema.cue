// Schema 1 of p3bot.cue, the manifest at the root of each p3bot tool's
// repository. Validate a manifest against it with:
//
//	cue vet <path to this file> p3bot.cue
//
// Every constraint sits at the top level so that command applies it. Structs
// stay open: an unknown field is allowed within a schema major, so adding a
// field never breaks an older p3bot.

import "struct"

schema!: 1

// GOOS/GOARCH pairs. A pattern, not a list of today's platforms, so a later
// platform stays valid on an older p3bot.
platforms!: [#Platform, ...#Platform]

binaries!: struct.MinFields(1)
binaries!: [Name=string]: {
	// "." or "./" and a slash-separated import path below the module root.
	// Each element starts with a letter, digit, "+", "_", "~", or "-" and
	// does not end in a dot. "..." is refused anywhere, because go reads it
	// as a package pattern, and so is a "~" and digits ending a name (a
	// Windows short name, which go rejects).
	package!: "." | (=~"^\\.(/[A-Za-z0-9_+~-]([A-Za-z0-9._+~-]*[A-Za-z0-9_+~-])?)+$" & !~"\\.\\.\\." & !~"~[0-9]+($|/|\\.)")
	skill?:   bool | *false

	// The probe argv must exit 0 and print one JSON object,
	// {"running":bool,"version":"..."}, where version is the running process's
	// version and may be absent when not running. Any other result means the
	// check failed. Each argv starts with the binary's own name.
	service?: {
		probe!: [Name, ...string]
		stop!: [Name, ...string]
	}
}

// Where the module's binaries keep what an uninstall leaves behind. p3bot
// resolves xdg as clikit/xdg does, so a manifest states no platform's
// defaults and a user's XDG variables are honoured. Its keys are the CLI names
// the binaries pass to clikit/xdg. paths holds only what lies elsewhere.
data?: {
	xdg?: #XDG
	paths?: [...#UserPath]
	...
}

// A dependency is a program found on PATH or another p3bot tool, never both.
// Each form forbids the other's fields, because unknown fields are allowed.
// Definitions are closed by default, so each ends in ... to stay open.
// A tool name absent from p3bot's index is a missing dependency, not an
// invalid manifest, so a tool added later stays loadable by an older p3bot.
dependencies?: [string]: #Program | #Tool

#Platform: =~"^[a-z0-9]+/[a-z0-9]+$"

#UserPath: =~"^(/|~/)"

// Closed, so a key that is not a single path element is refused by name.
#XDG: [=~"^[A-Za-z0-9_-][A-Za-z0-9._-]*$"]: [#Tier, ...#Tier]

#Tier: "config" | "data" | "state" | "cache"

#Program: {
	description!: #Text
	// Command names looked up on PATH, never tool dependencies.
	any_of!: [#Text, ...#Text]
	// Extra places to look, keyed by GOOS.
	paths?: [=~"^[a-z0-9]+$"]: [...#UserPath]
	obtain!: {
		linux!:  #Text
		darwin!: #Text
		...
	}
	tool?: _|_
	...
}

#Tool: {
	description!: #Text
	tool!:        #Text
	any_of?:      _|_
	paths?:       _|_
	obtain?:      _|_
	...
}

#Text: string & !=""
