# CI/CD

The shim's image is built and pushed by the **GitHub workflow**
(`deploy-shim.yml`: on push to `main` touching shim code → build → push to
`ghcr.io/liodali/terraform-provider-openship/registry-shim`), which then
**webhooks the Jenkins deployment job**. The job's pipeline is stored in our
Jenkins instance — intentionally not in this public repository. It pulls the
image on the VPS with podman, removes the previous container, runs the new
one directly behind Traefik (labels on the run command), and health-checks
discovery.

Repository secrets for the webhook (optional — without them the workflow
only publishes the image): `JENKINS_URL`, `JENKINS_AUTH` (user:api-token),
`JENKINS_JOB_TOKEN` (the job's remote-trigger token). Jenkins credentials:
`vps-ssh` (SSH key), `gpg-public-key` (secret file). The VPS also needs its
`/opt/tofu-registry/env` file (TOFU_HOST, TRAEFIK_RESOLVER,
TOFU_EXTERNAL_URL) and, for a private GHCR package, `podman login ghcr.io`.

Day-to-day the shim needs no redeploy — new provider versions are discovered
automatically from GitHub releases.