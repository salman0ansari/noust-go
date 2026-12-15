# Read an application's recorded run form

Use the [private snapshot viewer](GO.md#explore-a-disposable-copy) on an
authorized, standalone, closed v18 copy. Select an application and open
**Overview → How it is running**. Despite the bundled panel's present
tense, the card describes the saved configuration only. It cannot tell
you whether the app is healthy, running or even deployed.

## Interface

`GET /api/apps/{domain}/runs` and `GET /api/v1/apps/{domain}/runs` reach the
same authenticated handler. Supply the primary application name, not an
alias or URL. The existing snapshot viewer session or dedicated local
viewer token is required. There are no new permissions. Owner checks
validate the app → project → team and app → environment → same project
relationships. They do **not** restrict one viewer to one team. Only
operators allowed to read the entire copy should use it.

For a saved registry method the response looks like this:

```json
{"domain":"image.example.test","form":"container","via":"image","image":null}
```

All four fields are present. Responses are not cached. Success includes
`X-Noust-App-Runs-Source: snapshot`. The value `"image"` in **via** names
a method, not an image reference. **image** itself is always null.
The handler neither selects the registry address or credentials nor
looks up active image tags. It does not contact a service or Docker.

| Recorded type | form | via |
| --- | --- | --- |
| Static site or recognized server application | server | null |
| Compose stack | container | compose |
| Container with settings | container | dockerfile, railpack or image |
| Container predating its settings row | container | dockerfile |

The last row follows the pinned upstream fallback only if the settings
table exists and passes its schema checks. It is a default, **not**
evidence about a file on disk. Unsupported or ambiguous data is not
treated as a default.

## Refusals and limits

Missing authentication is refused before the lookup. Authenticated
non-GET API operations are not enabled. Invalid names and adopted or
literal unknown app types have no supported form (400); a missing
primary app returns 404. An unverifiable owner, malformed record,
unrecognized type or missing required schema returns 503. Links, service
controls, logs and container inspection in the upstream panel may still
be unavailable. The existing app detail response, not this endpoint,
supplies any displayed unit, account or folder.

[Reference cases](../internal/panel/testdata/app_runs.json) come from
the pinned Python implementation. The test narrows successful results
to the four recorded fields and suppresses private image values. Error
details are not expected to match the live server. The generated contract
and [ledger](go-api-coverage.tsv) count both prefixes once, as a **partial**
operation. To exercise the synthetic panel and loopback checks:

```sh
go test -mod=readonly -race -count=1 ./internal/panel ./internal/state
go test -mod=readonly -race -count=1 -run '^Test(RecordedAppRunsContract|PublishedOperationsOnLoopback|RecordedAppRunsOnLoopback)$' ./internal/contract/generate ./cmd/noust-go
```
