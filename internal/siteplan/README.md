# Static site preview

`siteplan.Preview(Site) (Plan, error)` builds **text for review**, not an
installed site. This package has no command, HTTP endpoint, file access,
network access, credentials or external dependencies. See the
[synthetic preview](testdata/static.conf.golden).

```go
site := siteplan.Site{
    Owner:     siteplan.Owner{ProjectID: 7, EnvironmentID: 42},
    Domain:    "docs.example.test",
    ReleaseID: "20240229-235959-abcdef0-3",
    Indexed:   []siteplan.Directory{siteplan.Root, siteplan.Public},
}
plan, err := siteplan.Preview(site)
// On success: plan.Directory == siteplan.Public
// plan.Root == "/__noust_preview__/sites/docs.example.test/current/public"
```

## What matches the Python deployer

The reference is Noust `7dc982b8`, in `src/noust/`:

- `deployers/static.py` and `deployers/base/project.py`: use the explicit
  publish directory, otherwise the first directory with an index in
  **public → dist → build → www → html → .** order, through the stable
  `current` path. Combine detection with `health_check`: if there is no
  selected `index.html`, return `ErrNoIndex` and no plan. An explicit
  choice without an index never falls back to a different directory.
- `templates/nginx/static.conf.j2` and `managers/site_policy.py`: retain
  the single non-TLS server name, index list, default security headers,
  gzip directives, asset extensions and cache policy, and the general
  `try_files $uri $uri/ /index.html` fallback.

The preview is **not** a byte-for-byte copy of an installed site. It has a
synthetic root and a fixed `127.0.0.1:8080` listener *in the text only*.
It requires the named host and explicit `:8080` authority, permits GET
and HEAD, and disables directory listings. Hidden paths are denied **before**
the asset regex, including `.well-known`. Asset responses repeat the security
headers because the cache header changes inheritance. Missing assets and
a missing fallback index get explicit 404s. There is no managed-site marker,
host logging configuration, ACME, TLS, custom policy, redirects, aliases,
proxying, provider integration or user-supplied directives.

## Adapter boundary

A future trusted adapter must authorize both owner IDs and the exact
application, independently verify the release and its public files (including
no links or private material), then supply the lowercase ASCII `.test` name,
release ID and a unique set of at most six verified directory choices.
No arbitrary paths are accepted. These are declarations, **not** filesystem
checks. The existing static release proof covers the root `index.html` only;
the separate index preview does not serve the hypothetical assets, nested
publish directories or SPA routes described here.

Use `siteplan.Verify(site, plan)` with freshly established facts. It compares
the complete result. The versioned review digest binds the owner, domain,
release ID, canonical index set, override, selection and rendered text.
It is not authentication, a digest of file contents or permission to deploy.
Never install this preview. A real installer would need its own policy for
operator-managed sites, host-specific validation, atomic changes and rollback.

`go test ./internal/siteplan` checks all 448 directory/override combinations,
the narrowed golden output, malformed input and changes to the review.
These are text and selection checks, not a real Nginx startup or traffic test.
