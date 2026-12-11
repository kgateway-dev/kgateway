# Gateway Translator Tests

`TestBasic` in [gateway_translator_test.go](/pkg/kgateway/translator/gateway/gateway_translator_test.go) translates Kubernetes resources into Envoy xDS and compares the result with a golden file.

- Inputs: `pkg/kgateway/translator/gateway/testutils/inputs/`. Goldens: `.../testutils/outputs/`.
- Add a case with `t.Run("<name>", ...)` calling `test(t, translatorTestCase{inputFiles: ..., outputFile: ..., gwNN: ...})`. The golden holds the xDS output and the resource statuses; the harness in [test/translator/test.go](/test/translator/test.go) compares both, so there is no separate status assertion.
- Never write goldens by hand. Generate them, then read the diff:

```bash
REFRESH_GOLDEN=true go test -run '^TestBasic$/^<name_with_underscores>$' ./pkg/kgateway/translator/gateway
```

Without `REFRESH_GOLDEN` a missing golden fails the test. Run the package with `REFRESH_GOLDEN=true` and no `-run` to regenerate every golden after a translator change.
