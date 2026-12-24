---
section: upgrade
group: Deployment
---
- **The Helm chart no longer has `reranker` or `transformer-server` subcharts.** The optional Python reranker and transformer server moved to their own repository, [TykTechnologies/ai-studio-extras](https://github.com/TykTechnologies/ai-studio-extras), which builds and publishes the same `tykio/reranker_cpu` and `tykio/transformer_server_cpu` images. A values file that sets `reranker:` or `transformer-server:` still installs: Helm ignores the unused keys, but nothing deploys them any more. If you run either service, deploy it yourself from the image.
