# Development

```sh
make test          # check fixtures, then go test -race ./...
make lint          # golangci-lint run ./...
make check-coverage # fail below the coverage threshold
make fmt           # gofmt -w .
```

The tests run offline. `testdata/spoke-1.json` holds Thanos responses taken from a read-only lab capture, with cluster names, hostnames and IDs replaced. `testdata/tier0-records.golden.json` is the expected output for the 20 Tier-0 measures. Regenerate it with `make update-golden` and review the diff. The example JSON in `docs/reporting-semantics.md` is generated the same way by `TestReportingDocExamples`, and `make update-golden` rewrites both. `TestReportingDocCoversEveryCode` fails if a rejection or diagnostic code has no row in that doc.
