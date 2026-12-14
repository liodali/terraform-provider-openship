# CI/CD

The shim's image is built and pushed by the **GitHub workflow**
(`deploy-shim.yml`: on push to `main` touching shim code → build → push to
**our Gitea container registry** — the registry URL, user, and token are
repository secrets, never committed), which then **webhooks the Jenkins
deployment job**. The job's pipeline is stored in our Jenkins instance —
intentionally not in this public repository. It runs on the deploy agent itself (no SSH involved): podman login against
the private registry, pull, remove the previous container, run the new one
directly behind Traefik (labels on the run command), and health-check
discovery.

Repository secrets for the registry + webhook:
`GITEA_REGISTRY`, `GITEA_REGISTRY_USER`, `GITEA_REGISTRY_TOKEN`,
`GITEA_REGISTRY_NAMESPACE` (image path namespace),
`JENKINS_URL`, `JENKINS_AUTH` (user:api-token), `JENKINS_JOB_TOKEN` (the
job's remote-trigger token). Without the Jenkins trio the workflow only
publishes the image. Jenkins credentials: `gitea-registry` (user/pass) and
`gpg-public-key` (secret file).

Day-to-day the shim needs no redeploy — new provider versions are discovered
automatically from GitHub releases.