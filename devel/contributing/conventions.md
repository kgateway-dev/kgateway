# Contribution Conventions

## Coding Conventions

- Bash
    - [Shell Style Guide](https://google.github.io/styleguide/shellguide.html)
- Go
    - [Effective Go](https://golang.org/doc/effective_go.html)
    - [Go's commenting conventions](http://blog.golang.org/godoc-documenting-go-code)
    - [Go Code Review Comments](https://github.com/golang/go/wiki/CodeReviewComments)
    - Errors:
        - Error variables with a fixed string should start with `Err` - [Examples from `io/fs`](https://pkg.go.dev/io/fs#pkg-variables)
        - Error types should be descriptive and end with `Error` - [PathError example from `io/fs`](https://pkg.go.dev/io/fs#PathError)

### API Conventions

See [API Conventions](/api/README.md) for more details about API conventions and contributing to the project's APIs.

### IR Conventions

IRs output by a KRT collection need an `Equals` that notices every change, or KRT silently drops updates.

- Compare every field in `Equals`. A field that is safe to skip gets `+noKrtEquals` on the last line of its leading comment, followed by the reason it is safe (what covers it). The `krtequals` analyzer in `make analyze` enforces that every field is compared or marked, but it does not require the reason, and some older markers still have none: new ones should give it.
- `make analyze` rejects `+krtEqualsTodo`.
- Do not use `reflect.DeepEqual`; the analyzer rejects it. The exception is a large upstream or API type with no protos inside, where DeepEqual can only err toward a needless recompute and a hand-written comparison would miss fields added later. Mark that line `//nolint:krtequals` with this reason.
- What the analyzer cannot check: compare protos with `proto.Equal`, not `==`, and unit test `Equals`. This has been a high-risk area for bugs.
- `test/testutils/equalstest` runs a mutation case per field and fails when an exported field is neither covered by a case nor listed as exempt (pass `equalstest.IncludeUnexported()` to hold unexported fields to the same rule). For an exempt field, add a test that proves the omission is safe by mutating it the way the collection really would.

## Testing conventions

See [writing tests](/devel/testing/writing-tests.md) for more details about writing tests.

## Directory and file conventions

- Avoid package sprawl. Find an appropriate subdirectory for new packages.
- Avoid general utility packages. Packages called "util" are suspect and instead names that describe the desired function should be preferred.
- All filenames should be lowercase.
- Go source files and directories use underscores, not dashes.
    - Package directories should generally avoid using separators as much as possible. When package names are multiple words, they usually should be in nested subdirectories.
- Document directories and filenames should use dashes rather than underscores.

### VSCode-specific conventions

VSCode supports section marking by adding comments prefixed with `MARK:`.

These marks will also show up on the [VSCode minimap](https://code.visualstudio.com/docs/getstarted/userinterface#_minimap).

Ideally files, methods, and functions are factored to be concise and easily parseable by reading.
However, in circumstances that require long files etc., `MARK:` comments are a good way of providing helpful
high-level indicators of where you are while navigating a file. Be sure to not abuse them!
