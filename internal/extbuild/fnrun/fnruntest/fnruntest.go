// Package fnruntest assembles tiny WASI modules for fnrun tests. Each program
// is built from raw opcodes; the WAT next to each builder is its source.
//
// Every module imports wasi_snapshot_preview1 fd_read (func 0), fd_write
// (func 1) and proc_exit (func 2), exports "memory" and "_start", and keeps an
// iovec scratch area at address 0..15.
package fnruntest

import "bytes"

const (
	funcFdRead   = 0
	funcFdWrite  = 1
	funcProcExit = 2
	funcStart    = 3 // first defined function

	fdStdin  = 0
	fdStdout = 1
	fdStderr = 2

	dataBase   = 64    // data segments start here
	bufBase    = 1024  // echo read buffer
	bufLen     = 65536 // echo read buffer size
	regionBase = 0x20000
	regionLen  = 1 << 20 // 1 MiB fill region for big outputs
)

// Opcodes used by the programs below.
const (
	opBlock    = 0x02
	opLoop     = 0x03
	opIf       = 0x04
	opEnd      = 0x0b
	opBr       = 0x0c
	opBrIf     = 0x0d
	opCall     = 0x10
	opDrop     = 0x1a
	opLocalGet = 0x20
	opLocalSet = 0x21
	opI32Load  = 0x28
	opI32Store = 0x36
	opI32Str8  = 0x3a
	opMemGrow  = 0x40
	opI32Const = 0x41
	opI32Eq    = 0x46
	opI32LtS   = 0x48
	opI32Add   = 0x6a
	blockVoid  = 0x40
)

type segment struct {
	offset int32
	data   []byte
}

type module struct {
	envImport bool // import env.host too (a dynamically linked javy module)
	minPages  uint32
	locals    uint32 // i32 locals of _start
	body      []byte // _start body, without the trailing end
	segments  []segment
	recursive bool // _start calls itself (body ignored)
}

func uleb(v uint64) []byte {
	var out []byte
	for {
		b := byte(v & 0x7f)
		v >>= 7
		if v != 0 {
			out = append(out, b|0x80)
			continue
		}
		return append(out, b)
	}
}

func sleb(v int64) []byte {
	var out []byte
	for {
		b := byte(v & 0x7f)
		v >>= 7
		if (v == 0 && b&0x40 == 0) || (v == -1 && b&0x40 != 0) {
			return append(out, b)
		}
		out = append(out, b|0x80)
	}
}

func i32(v int32) []byte { return append([]byte{opI32Const}, sleb(int64(v))...) }

func name(s string) []byte { return append(uleb(uint64(len(s))), s...) }

func vec(items ...[]byte) []byte {
	out := uleb(uint64(len(items)))
	for _, it := range items {
		out = append(out, it...)
	}
	return out
}

func section(id byte, payload []byte) []byte {
	return append(append([]byte{id}, uleb(uint64(len(payload)))...), payload...)
}

func cat(parts ...[]byte) []byte { return bytes.Join(parts, nil) }

func (m module) bytes() []byte {
	const i32t = 0x7f
	types := vec(
		[]byte{0x60, 4, i32t, i32t, i32t, i32t, 1, i32t}, // 0: (i32 x4) -> i32
		[]byte{0x60, 1, i32t, 0},                         // 1: (i32) -> ()
		[]byte{0x60, 0, 0},                               // 2: () -> ()
	)
	wasi := "wasi_snapshot_preview1"
	imports := [][]byte{
		cat(name(wasi), name("fd_read"), []byte{0x00, 0}),
		cat(name(wasi), name("fd_write"), []byte{0x00, 0}),
		cat(name(wasi), name("proc_exit"), []byte{0x00, 1}),
	}
	start := funcStart
	if m.envImport {
		imports = append(imports, cat(name("env"), name("host"), []byte{0x00, 2}))
		start++
	}
	body := m.body
	if m.recursive {
		body = []byte{opCall, byte(start)}
	}
	var locals []byte
	if m.locals > 0 {
		locals = vec(cat(uleb(uint64(m.locals)), []byte{i32t}))
	} else {
		locals = vec()
	}
	code := cat(locals, body, []byte{opEnd})
	minPages := m.minPages
	if minPages == 0 {
		minPages = 1
	}
	var data [][]byte
	for _, s := range m.segments {
		data = append(data, cat([]byte{0x00}, i32(s.offset), []byte{opEnd}, uleb(uint64(len(s.data))), s.data))
	}
	return cat(
		[]byte{0x00, 'a', 's', 'm', 0x01, 0x00, 0x00, 0x00},
		section(1, types),
		section(2, vec(imports...)),
		section(3, vec([]byte{2})),
		section(5, vec(cat([]byte{0x00}, uleb(uint64(minPages))))),
		section(7, vec(
			cat(name("memory"), []byte{0x02, 0}),
			cat(name("_start"), []byte{0x00}, uleb(uint64(start))),
		)),
		section(10, vec(cat(uleb(uint64(len(code))), code))),
		section(11, vec(data...)),
	)
}

// write emits fd_write(fd, iov{ptr,len}) and drops the result.
func write(fd, ptr, n int32) []byte {
	return cat(
		i32(0), i32(ptr), []byte{opI32Store, 2, 0},
		i32(4), i32(n), []byte{opI32Store, 2, 0},
		i32(fd), i32(0), i32(1), i32(8), []byte{opCall, funcFdWrite, opDrop},
	)
}

func exit(code int32) []byte { return cat(i32(code), []byte{opCall, funcProcExit}) }

// writer builds a module that writes each (fd, text) pair in order.
func writer(parts ...part) module {
	var m module
	off := int32(dataBase)
	for _, p := range parts {
		m.segments = append(m.segments, segment{offset: off, data: []byte(p.text)})
		m.body = append(m.body, write(p.fd, off, int32(len(p.text)))...)
		off += int32(len(p.text))
	}
	return m
}

type part struct {
	fd   int32
	text string
}

func out(fd int32, text string) part { return part{fd, text} }

// Echo copies stdin (up to 64 KiB) to stdout.
//
//	(func $_start
//	  (i32.store (i32.const 0) (i32.const 1024)) (i32.store (i32.const 4) (i32.const 65536))
//	  (drop (call $fd_read (i32.const 0) (i32.const 0) (i32.const 1) (i32.const 8)))
//	  (i32.store (i32.const 4) (i32.load (i32.const 8)))
//	  (drop (call $fd_write (i32.const 1) (i32.const 0) (i32.const 1) (i32.const 8))))
func Echo() []byte {
	m := module{minPages: 2, body: cat(
		i32(0), i32(bufBase), []byte{opI32Store, 2, 0},
		i32(4), i32(bufLen), []byte{opI32Store, 2, 0},
		i32(fdStdin), i32(0), i32(1), i32(8), []byte{opCall, funcFdRead, opDrop},
		i32(4), i32(8), []byte{opI32Load, 2, 0}, []byte{opI32Store, 2, 0},
		i32(fdStdout), i32(0), i32(1), i32(8), []byte{opCall, funcFdWrite, opDrop},
	)}
	return m.bytes()
}

// Stdout writes text to stdout and returns.
func Stdout(text string) []byte { return writer(out(fdStdout, text)).bytes() }

// StdoutStderr writes stdout and stderr texts and returns.
func StdoutStderr(stdout, stderr string) []byte {
	return writer(out(fdStdout, stdout), out(fdStderr, stderr)).bytes()
}

// Exit writes text to stdout, then calls proc_exit(code).
func Exit(text string, code int32) []byte {
	m := writer(out(fdStdout, text))
	m.body = append(m.body, exit(code)...)
	return m.bytes()
}

// Recurse calls itself forever: (func $_start (call $_start)).
func Recurse() []byte { return module{recursive: true}.bytes() }

// Spin loops forever: (func $_start (loop $l (br $l))).
func Spin() []byte {
	return module{body: []byte{opLoop, blockVoid, opBr, 0, opEnd}}.bytes()
}

// GrowAll grows memory one page at a time until memory.grow fails, then
// writes {} to stdout.
//
//	(block $done (loop $l
//	  (br_if $done (i32.eq (memory.grow (i32.const 1)) (i32.const -1)))
//	  (br $l)))
func GrowAll() []byte {
	m := writer(out(fdStdout, "{}"))
	m.body = cat(
		[]byte{opBlock, blockVoid, opLoop, blockVoid},
		i32(1), []byte{opMemGrow, 0}, i32(-1), []byte{opI32Eq, opBrIf, 1},
		[]byte{opBr, 0, opEnd, opEnd},
		m.body,
	)
	return m.bytes()
}

// BigArray writes a JSON array of n strings of 1 MiB 'a' each to stdout.
//
//	fill [region, region+1MiB) with 'a'; write `["`;
//	(loop $l write(region) i++ (if (i < n) (then write(`","`) (br $l)))); write `"]`
func BigArray(n int32) []byte {
	const open, sep, closing = `["`, `","`, `"]`
	m := module{minPages: (regionBase + regionLen) / 65536, locals: 1, segments: []segment{
		{offset: dataBase, data: []byte(open)},
		{offset: dataBase + 2, data: []byte(sep)},
		{offset: dataBase + 5, data: []byte(closing)},
	}}
	fill := cat(
		// local0 = 0; loop: store8(region+local0, 'a'); local0++; br_if local0 < len
		[]byte{opLoop, blockVoid},
		i32(regionBase), []byte{opLocalGet, 0, opI32Add}, i32('a'), []byte{opI32Str8, 0, 0},
		[]byte{opLocalGet, 0}, i32(1), []byte{opI32Add, opLocalSet, 0},
		[]byte{opLocalGet, 0}, i32(regionLen), []byte{opI32LtS, opBrIf, 0, opEnd},
		i32(0), []byte{opLocalSet, 0},
	)
	loop := cat(
		[]byte{opLoop, blockVoid},
		write(fdStdout, regionBase, regionLen),
		[]byte{opLocalGet, 0}, i32(1), []byte{opI32Add, opLocalSet, 0},
		[]byte{opLocalGet, 0}, i32(n), []byte{opI32LtS, opIf, blockVoid},
		write(fdStdout, dataBase+2, 3),
		[]byte{opBr, 1, opEnd, opEnd},
	)
	m.body = cat(fill, write(fdStdout, dataBase, 2), loop, write(fdStdout, dataBase+5, 2))
	return m.bytes()
}

// EnvImport is Stdout("{}") that also imports env.host, like a javy module
// built with dynamic linking.
func EnvImport() []byte {
	m := writer(out(fdStdout, "{}"))
	m.envImport = true
	return m.bytes()
}
