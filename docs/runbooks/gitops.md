# Runbook: deploys (Argo CD, Sealed Secrets, the gateway image)

Design: [ADR-0007](../adr/0007-gitops-and-supply-chain.md).

## How it works (30 seconds)
- Argo CD deploys everything from `main`: the root Application (`deploy/argocd/root.yaml`)
  deploys the twelve in `deploy/argocd/apps`, in sync waves. Git is polled every ~60 s.
- Self-heal is on: a `kubectl` change to a managed object is undone within seconds.
- A gateway change merged to main: the `images` workflow builds, scans, signs and attests
  the image, then `github-actions[bot]` commits its digest to
  `deploy/apps/gateway/kustomization.yaml`. Argo CD rolls that out.
- Secrets are SealedSecrets in git. The Sealed Secrets controller decrypts them with the
  key restored from `.secrets/sealing-keys.json` by `make up`.

## First look
```bash
kubectl -n argocd get applications            # SYNC STATUS / HEALTH STATUS per app
make argocd-ui                                # http://localhost:8081, per-object diff and events
kubectl -n argocd get application <app> -o jsonpath='{.status.conditions}'
kubectl -n argocd logs statefulset/argocd-application-controller --since=15m | grep -i error
```

## An app is OutOfSync and stays that way
1. Open it in the UI and look at the diff. Common causes:
   - **Sync failed** (operation state shows the error): an invalid manifest, a CRD missing
     because an earlier wave is not Healthy, a quota exceeded. Fix it in git; the retry
     (5 times, up to 3 min apart) picks it up, or click Sync.
   - **A field the cluster changes on its own** (a controller or webhook defaults it) and
     the diff never goes away: add it to `ignoreDifferences` in that Application, not a
     manual sync loop.
2. `make lint` reproduces manifest errors locally: kubeconform validates every kustomization.

## An app is Degraded or Progressing for minutes
Argo CD reports the health of what it deployed. Go to the object it names:
```bash
kubectl -n <ns> get pods; kubectl -n <ns> describe pod <pod>; kubectl -n <ns> get events --sort-by=.lastTimestamp
```
A later wave waits for this one, so one Degraded app can hold up the gateway on a fresh `make up`.

## A SealedSecret does not decrypt
Symptom: the Secret is missing, the SealedSecret's status shows `no key could decrypt secret`,
pods wait in `CreateContainerConfigError`.
1. `kubectl -n sealed-secrets logs deploy/sealed-secrets-controller | tail`
2. Cause is almost always a cluster with a different key than the one the files were sealed for:
   - `.secrets/sealing-keys.json` exists → it was not restored before the controller started.
     `./scripts/sealed-secrets.sh restore`, then
     `kubectl -n sealed-secrets rollout restart deploy/sealed-secrets-controller`.
   - The backup is lost → the old secrets cannot be recovered. Re-seal with the new key:
     `make secrets`, commit and push the changed `sealed-*.yaml` files. (Dev secrets: the
     values in `.secrets/` are reused; only the encryption changes.)
3. Only in the **weekly-report** CI run: the `SEALING_KEYS` repository secret is older than
   the laptop's key backup. The controller adds a key every 30 days and `make secrets`
   seals with the newest one. Refresh the secret:
   `base64 -w0 .secrets/sealing-keys.json | gh secret set SEALING_KEYS`
4. Never commit the key or anything from `.secrets/`.

## Roll back a bad gateway deploy
```bash
git log --oneline -- deploy/apps/gateway/kustomization.yaml   # one "Deploy gateway ..." commit per release
git revert <that commit> && git push                           # Argo CD rolls back within ~1 min
```
The revert pins the previous digest, which was signed when it shipped. Fix forward in a
normal PR afterwards. Don't `kubectl set image`: self-heal undoes it.

## The images workflow fails
- **Trivy:** a HIGH/CRITICAL vulnerability with a fix exists. Bump the base image or the Go
  module named in the report (artifact `gateway-sbom-and-scan`). Don't add `--ignore` without
  a reason written next to it.
- **cosign verify:** the certificate identity didn't match. The workflow file path or branch
  changed; the identity is `<repo>/.github/workflows/images.yml@refs/heads/main`.
- **deploy job:** the push was rejected three times (main moved). Re-run the job; it rebases.

## Check what is running
```bash
kubectl -n gateway get deploy gateway -o jsonpath='{.spec.template.spec.containers[0].image}'
cosign verify ghcr.io/sneha6102181-glitch/tollbooth-gateway@sha256:<digest> \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com \
  --certificate-identity-regexp '^https://github.com/sneha6102181-glitch/TollBooth/\.github/workflows/images\.yml@refs/heads/main$'
```

## Try a change without pushing
```bash
make dev-pause APP=serving     # Argo CD stops syncing that app (and root)
kubectl apply -k deploy/apps/serving
make dev-resume                # git wins again; your kubectl changes are undone
```
`make gateway-dev` does the same for a local gateway build.
