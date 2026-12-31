# Run Tests
- [Background](#background)
- [Common Make Targets](#common-make-targets)
  - [go-test](#go-test)
  - [go-test-with-coverage](#go-test-with-coverage)
  - [unit](#unit)
- [Environment Variables](#environment-variables)
  - [TEST_PKG](#test_pkg)
  - [GO_TEST_USER_ARGS](#go_test_user_args)

## Background
Kgateway tests are standard Go tests (`func TestXxx(t *testing.T)`, with `t.Run` subtests), run with `go test`. Many tests use the [Gomega](https://onsi.github.io/gomega/) matcher library for assertions (`g := gomega.NewWithT(t)`). For more details about how to write tests, check out our [writing tests docs](writing-tests.md).

## Common Make Targets
There are a few common make targets that can be used to run tests

### go-test
Run tests using `go test` (through [gotestsum](https://github.com/gotestyourself/gotestsum)). This is the base target used by the other test targets, and by CI. `make test` is an alias for it. Use the `TEST_PKG` environment variable to specify which packages to test, and `GO_TEST_USER_ARGS` to pass additional arguments like `-run` regex patterns for test selection.

### go-test-with-coverage
Run tests with coverage reporting using `go test`. `make test-with-coverage` does the same and then opens the HTML coverage report.

### unit
Run all unit tests (everything except e2e tests). CI runs this with coverage, as `make unit-with-coverage`.

## Environment Variables
Shared environment variables that can be used to control the behavior of the tests are defined in [env.go](/test/testutils/env.go). Below are a few that are commonly used:

#### TEST_PKG
The `TEST_PKG` environment variable can be used to run a specific test suite. For example, to run the `test` test suite, you can run:
```bash
TEST_PKG=./test make test
```

If you would like to run multiple test suites, you can separate them with a space:
```bash
TEST_PKG="./package1 ./package2" make test
```

If you would like to recursively run tests in a directory, you can use the `...` syntax:
```bash
TEST_PKG=./test/... make test
```

#### GO_TEST_USER_ARGS
The `GO_TEST_USER_ARGS` environment variable can be used to pass additional arguments to `go test` when using the `go-test` (or `test`) target. For example, to run specific tests matching a regex pattern:
```bash
TEST_PKG=./test/e2e/tests GO_TEST_USER_ARGS="-run ^TestKgateway$" make go-test
```