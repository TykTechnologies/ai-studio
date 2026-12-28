---
section: fixes
group: Deployment
---
- **The Microgateway's example Docker Compose file starts.** `microgateway/deployments/docker-compose.yml` could not build the image, named a Prometheus configuration that was not there, set an `ENCRYPTION_KEY` of 35 characters, which the gateway refuses, and had a health check that never passed. The image now also builds from a checkout without the `enterprise` submodule. The passwords, keys and tokens in the file are examples: replace them before you use it for more than a trial.
