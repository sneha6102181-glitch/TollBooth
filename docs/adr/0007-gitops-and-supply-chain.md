# ADR-0007: Deploy from git with Argo CD; seal secrets; ship only signed images, pinned by digest

Status: accepted (phase 5). Numbers measured on the reference laptop (see ADR-0003).

## Context
Until phase 4, `make up` ran a chain of `helm install` and `kubectl apply` steps from the
laptop. What ran in the cluster was whatever the last person applied, from whatever
checkout they had. Nothing stopped a hand edit from drifting away from the repo, secrets
were created by a script and existed only in the cluster, and the gateway image was built
locally with no record of what went into it.

Goal: what runs is what is in `main`, every change goes through a pull request and CI, and
the gateway image that runs can be traced back to the commit and workflow that built it.

## Decision

### 1. Argo CD, app-of-apps, one deploy path
`make up` creates the cluster and the things only a laptop needs (models on the node disk,
side-loaded images), installs Argo CD with Helm, and applies one root Application
(`deploy/argocd/root.yaml`). The root deploys the twelve Applications in
`deploy/argocd/apps`: platform charts at pinned versions with values from this repo, and the
app kustomizations. Every Application has `automated: {prune: true, selfHeal: true}`.
- **Pull, not push.** CI never gets cluster credentials. The cluster reads git; a laptop
  cluster behind NAT could not be pushed to anyway, and a CI job with cluster-admin is the
  bigger risk in a real setup.
- **Argo CD over Flux.** Both would do. Argo CD's UI shows the sync waves and the diff for
  each object, which is what someone new to the repo needs to see. Cost: 383 MiB measured
  for all Argo CD pods, after trimming Dex, notifications and the ApplicationSet controller
  (`deploy/argocd/values.yaml`).
- **One deploy path.** The old per-component `make` install targets were deleted. With
  self-heal on, a second path would just be undone by Argo CD, which looks like a bug.
  `make dev-pause APP=x` / `make dev-resume` step around Argo CD for one app while trying
  unpushed changes; `make gateway-dev` runs a local gateway build that way.
- **Order by sync waves:** Sealed Secrets (-5), the monitoring namespace and Grafana's
  secret, CRD-providing charts, the rest of observability, data and serving, then the
  gateway (1). Argo CD dropped health checks for Applications in 1.8, so without the Lua
  health check in `values.yaml` all waves start at once and apps that need CRDs fail first.
- **Reconcile every 60 s** instead of the 120-180 s default: a merge is live within about a
  minute. The cost is more git polling, irrelevant at this size.
- **No finalizers on Applications.** Deleting an Application from git does not delete what
  it deployed, so the Postgres data is never one bad commit away from being pruned.

Measured: a rebuild from zero took about 400 s, about the same as the old imperative
`make up`. A NetworkPolicy deleted by hand was put back by self-heal in 1 s.

### 2. Sealed Secrets: encrypted secrets in git
GitOps needs every object in git, secrets included. `make secrets` still generates values
into `.secrets/` (gitignored), then seals each Secret with `kubeseal` into a SealedSecret
next to the app that uses it. Only the controller in the cluster, holding the private key,
can decrypt them.
- **Over SOPS:** SOPS needs Argo CD plugins (or KSOPS) and a key Argo CD can read. Sealed
  Secrets is one controller and plain YAML in git.
- **Over External Secrets Operator:** the right answer with a cloud secret store (AWS
  Secrets Manager, Vault). A laptop has none, and running Vault just to have one would cost
  more memory than it teaches.
- **The key survives rebuilds.** A new cluster would generate a new key pair and could not
  decrypt what is in git. `scripts/sealed-secrets.sh restore` puts the backed-up keys into
  the namespace before Argo CD installs the controller (the controller uses existing keys
  on start); `backup` saves them after sync. Verified: after a full rebuild all 5
  SealedSecrets decrypted. The backup is in `.secrets/` (gitignored), never in git. One
  copy leaves the laptop on purpose: the `SEALING_KEYS` repository secret, so the weekly
  CI cluster can decrypt the same files. That was a deliberate trade: the key protects
  only dev passwords of a cluster nobody can reach from the internet. With production
  secrets, CI would get its own key and its own sealed files instead.
- **No pointless diffs.** Sealing is randomized: re-sealing an unchanged value produces a
  new file. `secrets.sh` decrypts the existing file with the local key and re-seals only
  when the value changed. Verified: a second run left all five files byte-identical.

### 3. The gateway image: scanned, SBOM, signed keyless, pinned by digest
`.github/workflows/images.yml`, on every PR that touches the gateway: build, Trivy scan
(fails on HIGH/CRITICAL with a fix available), SPDX SBOM with Syft. On `main` it also:
1. pushes to GHCR,
2. signs the **digest** with cosign, keyless: the job's GitHub OIDC token gets a
   short-lived Sigstore certificate naming this workflow and ref, so there is no signing
   key to store, rotate or leak,
3. attaches the SBOM as a signed attestation,
4. verifies both against this workflow's exact identity before the job passes,
5. a separate job with `contents: write` (the build job has read-only access) commits the
   new digest into `deploy/apps/gateway/kustomization.yaml`. Argo CD rolls it out.

Measured: 0 fixable HIGH/CRITICAL findings; verification passes for this workflow's
identity and fails for any other. The full loop ran with nobody touching the cluster:
push → CI built and signed → `github-actions[bot]` committed the digest (b1247a3) → Argo CD
deployed it. Commits made with `GITHUB_TOKEN` don't trigger workflows, so the bot commit
can't start a loop.

**Digest, never a tag.** A tag can be moved to another image after it was signed and
reviewed. The digest in git is the image that runs, and `git log` on the kustomization
is the deploy history.

### 4. The CI tools are pinned and checked like dependencies
`make tools` installs ten CLIs (kubeconform, golangci-lint, opa, cosign, syft, trivy,
kubeseal, infracost, argocd, kind) into `./bin`, each checked against the sha256 in
`config/tools.lock`. CI uses the same binaries as the laptop, and runs them instead of
third-party actions; the actions that remain are pinned to commit SHAs. Verified: a wrong
hash stops the install.

### 5. NetworkPolicies: default deny per app namespace
`serving`, `gateway` and `data` deny all traffic, then allow only their real flows. Model
servers accept the gateway and Prometheus and have no egress at all (they read weights from
a local volume). Postgres and Valkey accept only the gateway. kindnet enforces
NetworkPolicy, checked before writing them. `make netpol-check` probes 17 flows from inside
the real pods (ephemeral debug containers get the pod's own policies): 17/17 pass, and with
`serving`'s default deny removed it reports exactly the 3 flows that open.

## Consequences
- **To deploy, merge to main.** `kubectl apply` by hand is undone within seconds. Hotfixes
  go through a PR too; the pause targets exist for experiments, not production.
- **Rollback = `git revert`** of the commit (for the gateway, the bot's digest commit).
- **The laptop's `.secrets/sealing-keys.json` is now critical.** Lose it and every
  SealedSecret in git must be re-sealed (`make secrets` with a new key). In a cloud setup the
  key would live in a KMS-backed store, or secrets would come from External Secrets.
- **Not verified at admission.** CI verifies the signature before pinning, and Argo CD only
  deploys the digest from git, but the cluster itself does not check signatures. Someone
  with write access to `main` could pin an unsigned image. The fix is an admission policy
  (Kyverno `verifyImages` or the Sigstore policy-controller) with the same identity as
  step 3. Left out to save memory on the 9 GB VM; its cost was not measured.
- **Argo CD adds 383 MiB** and becomes the thing that must be healthy for any change to
  ship. If it is down, the cluster keeps running as it is; nothing is undeployed.
