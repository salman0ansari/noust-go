# Foreground delivery for one private static fixture

The `delivery` commands rehearse a first selection or update in one
operator-owned **synthetic** `.test` fixture. They use the existing paired
v2 SQLite ledger, release journal, cancellation barrier and recovery.
There is no login, public server, network socket, subprocess, shell,
package manager, payload execution, inventory import or host deployment.
An approval is an explicit local fixture decision, not authentication.

## Initialize and launch

On Linux amd64 or arm64 with CGO enabled, as an ordinary user, create a
fresh 0700 lab and an owned 0700 `incoming` static docroot. Provide only
a trusted inert fixture, with a nonempty root `index.html`. The operator
supplies expected tree and index SHA-256 pins from a trusted review of
these exact static bytes. Choose positive project and environment
identifiers for the disposable fixture; they are not inventory IDs
looked up on the host.

```sh
umask 077
lab=$(mktemp -d /tmp/noust-delivery-XXXXXXXX)
mkdir -m 0700 "$lab/incoming"
printf '%s' '<p>Synthetic local fixture</p>' > "$lab/incoming/index.html"
"$bin" delivery init-local --lab "$lab" --domain demo.example.test \
  --project-id 1001 --environment-id 1002
```

Initialization creates only the new paired `ledger` and `workspace`
siblings, never adopts an existing queue or another release root.
A failed or unreported initialization may leave an owned partial pair;
inspect it instead of retrying in place.

A trusted local controller launches `delivery work-local` with the same
four identity flags, plus `--expect CURRENT`, `--sha256 TREE` and
`--index-sha256 INDEX`. Use `--expect -` for the first release only.
Supply separate same-owner 0600 **anonymous pipes** for stdin and stdout,
with stderr separate. A terminal, named FIFO, shared descriptor or
redirected file is not supported for this protocol. Control of the pipe
ends is the controller's responsibility.

Ordinary boot refuses an unfinished paired job or release journal without
reconciling anything. It independently reviews the fixed `incoming`
source, checks all three launch pins and creates an inactive stage before
READY. The paired `current` selection and ledger are not changed by
this staging. A lost READY may leave that inert stage; it authorizes no
job. Start a new worker for a new candidate.

## Private receipts and transitions

Requests are canonical compact JSON followed by LF, at most 512 bytes.
Field order is the order shown. Send one request at a time and wait for
its single response. Start at sequence 1 and increase by one for every
frame. Partial, oversized, malformed or out-of-sequence frames stop the
protocol. Idle waiting is cancellable; partial frames and writes have
deadlines. No envelope carries a filesystem path, capability, URL,
program, output body or arbitrary job metadata.

READY uses sequence zero, operation `ready`, result `ready` and
`local_only: true`. Work READY reports mode `work`, state `ready`,
the actual inactive `stage`, `current` (empty for a first deploy),
`sha256` and `index_sha256`. Recover READY reports mode `recover`,
state `readonly`, actual current and selection pins if present, and no
new stage.

| Request, in field order | Result |
| --- | --- |
| `seq,op="status"` | Current worker phase, not a job or cached selection. |
| `seq,op="submit",job` | One real queued row for the exact READY stage, still inactive. |
| `seq,op="approve",job,stage,expect,sha256,index_sha256` | Acknowledges the separate exact decision while the row is pending. Uses `expect: ""` for a first deploy. Starts at most one async paired attempt **after** the approval receipt is successfully written. |
| `seq,op="get",job` | The exact durable job state and bounded flags, even while the private attempt runs. Never infers selection from a ledger row. |
| `seq,op="cancel",job` | Retires the current waiting job or requests cancellation only through the existing pre-activation barrier. A terminal or activating row is refused. |
| `seq,op="quit"` | Stops admitting work and closes after bounded cleanup. The acknowledgement alone is not a terminal job result. |

The job ID is exactly eight lowercase hexadecimal digits. A job receipt
reports `job`, `kind`, `release_id`, `state`, `interrupted`,
`cancel_requested` and `activating`. In particular a queued
acknowledgement reports `pending`, and `approved` does not mean succeeded.
A valid refused command returns `refused` and a fixed reason. Only a
durable `completed` row is shown as such; no synchronous command receipt
pretends to be a finished switch. There are no unsolicited progress frames.

Normal EOF retires the worker, never infers or retries approval. A waiting
unapproved row stays pending on disk; another `work-local` will refuse it
rather than reclaim it. EOF, quit or TERM cancels and boundedly joins any
owned attempt before closing the queue; if an outcome cannot be proved,
the worker exits with a recovery instruction. The existing barrier still
decides whether activation or cancellation won.

An explicit `delivery recover-local` with only the four identity flags
opens the same existing pair, reconciles its recorded evidence and
reports actual completed/interrupted state via `get`. It has no source
input, stage, approval, cancellation or replay. Use it only against the
same owner-private fixture; uncertain state is not authorization to retry.
