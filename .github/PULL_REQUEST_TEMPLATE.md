## Summary

<!-- Describe what this PR changes and link the issue (`Closes #N` or `Refs #N`). -->

## Verification

- [ ] `make check` passes (`gofmt`, `go vet`, `go test -race`, `go build`, `tofu fmt -check`)
- [ ] Generated client code is up to date (when `api/openapi.yaml` or `oapi-codegen` config changed)
- [ ] New resources implement `ImportState` and handle `404` on `Read`
- [ ] No secrets, bearer tokens, or customer data committed
