---
section: upgrade
group: Gateway
---
- **Microgateway logs are JSON when `LOG_FORMAT=json`.** This includes the Docker image and the Compose files, which set it. Log parsers that expected console text from a Microgateway in json mode now receive one JSON object per line. Set `LOG_FORMAT=text` to keep console output.
- **With `LOG_LEVEL` unset, the Microgateway logs at `info` from startup.** Its debug lines from configuration loading no longer print unless `LOG_LEVEL=debug`.
