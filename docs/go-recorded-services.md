# Recorded services for one application

Use this Linux command to answer **what the database recorded**. It does not
ask a service manager what is running. A disabled unit can have the saved
status `active`, and an enabled one can be `inactive`.

## Run it

Use the [build instructions](GO.md#build-and-verify). Point `NOUST_DATA_DIR`
at your **existing, verified, closed** Noust v18 SQLite backup directory,
never a running installation. Keep the file unchanged for the whole read.
Do not share the report: service and application names can be sensitive.

```sh
# Replace the example directory and app with ones in your own private copy.
export NOUST_DATA_DIR=/absolute/path/to/private-copy
"$bin" service list --snapshot --app app.example.test
"$bin" service list --snapshot --app app.example.test --status active --enabled no --json
```

The command requires a non-root operator and a clean, absolute path with
no symlink components. Both the selected directory and its `state/`
subdirectory must belong to that operator and have mode 0700. Ancestors
must belong to the operator or root and not be writable by other users
(root-owned sticky directories such as `/tmp` are allowed). Its
`state/noust.db` must be an operator-owned regular file, mode 0400 or
0600, with one link and no SQLite sidecars. There is no fallback to a
live path or another database. These checks do not protect against a
malicious program running as the same user.

- Give exactly one `--snapshot` and one `--app` with the bare primary domain.
  ASCII case is normalized. URLs, aliases as owner selectors, numeric
  addresses, wildcard searches and unscoped listing are not supported.
- Optional filters combine with AND: `--status active|inactive|failed` and
  `--enabled yes|no`. Omit a filter to include all its saved values.
  `--json` may also come before `service`.
- An empty list means **no matching linked records**. Unlinked units
  cannot be attributed to an app and are excluded. The app must have
  consistent numeric team, project and environment links. This is a data
  integrity check, not a tenant authorization check: the operator is
  already trusted with the whole backup.
- More than 2,048 linked rows, malformed data, ambiguous names or an
  unsupported schema fail the report even if a filter would hide the
  problem. No partial list is printed. An unknown owner is an error.

For example, the second command on the checked-in synthetic test data prints:

```json
{"app":"app.example.test","items":[{"name":"api@green","enabled":false,"status":"active"}],"snapshot":true}
```

The report orders rows by saved creation text, newest first, then by
ascending numeric ID for ties. Only the recorded name, enabled flag and
status appear per row. It does not read command lines, directories, unit
contents, environment values or logs. It cannot start, stop or alter a
unit and adds no HTTP route.

## Verify without a real backup

```sh
go test -race -count=1 -v -run '^Test(Service|RecordedServices)' \
  ./cmd/noust-go ./internal/cli ./internal/state
```

`TestServiceCLIReadOnly` builds a disposable database from
[`snapshot.sql`](../internal/state/testdata/snapshot.sql) and
[`service_inventory.sql`](../internal/state/testdata/service_inventory.sql).
It checks 72 exact JSON reports across three applications, four status
choices, three enabled choices and both flag positions. The tests also
cover private path requirements, refusal before opening a snapshot,
corrupt hidden rows and redaction. See the
[store comparison notes](../internal/state/SERVICE_INVENTORY.md) for
differences from Python's live service list.
