# Releases

What each tag changes for a program that uses rbgo, beyond GitHub's generated
list of pull requests. Below v1 a breaking change bumps the MINOR number.

## v0.9.0

85 commits since v0.8.5. The Go embedding API (`interp.go`, `value.go`,
`define.go`, `run.go`) is unchanged; one dependency moved in `go.mod`.

### Breaking (Ruby-facing)

- `Augeas.create` takes ruby-augeas's real signature, an options hash
  (`Augeas.create(root: "/", loadpath: "/lens")`). The three positional
  arguments it used to accept, copied from `Augeas.open`, now raise
  `TypeError` (#952, recorded in #956).

### Added

- `Augeas#close`, `Augeas.create`'s block form, and a `SystemCallError` from any
  method of a closed handle (#952).
- `Resolv::DNS#close` returns `nil` instead of raising `NotImplementedError`
  (#951).
- `Socket::SO_OOBINLINE` (#922); `Net::FTP.default_passive` (#928).
- ndarray reductions and `cumsum` accept `axis:` (#883).

### Changed to match MRI 4.0

- `RUBY_VERSION` reports 4.0.9 (#882), then 4.0.10, with MRI 4.0.10's own
  `RUBY_RELEASE_DATE` and `RUBY_REVISION`; `JSON::VERSION` is `"2.18.3"`.
- On Windows a failed call raises the `Errno::` class MRI raises there: every
  Win32 and Winsock code goes through MRI's own map (`rb_w32_map_errno`), so
  for example `ERROR_PATH_NOT_FOUND` raises `Errno::ENOENT` (#982).
- `IO`: `#pwrite`/`#pread` reach the file (#970), a flush writes only what the
  stream wrote and only into the file it opened (#971, #978), `#ungetc`'s bytes
  stay out of the file (#977), every open file is flushed at interpreter
  teardown (#948), and `#close_read`/`#close_write` release the `flock` (#981).
- `Object.constants` stops listing qualified index keys (#946).
- `Process.exit!` skips `at_exit` handlers (#947).
- `Image.open` takes no block (#958).
