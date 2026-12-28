---
section: fixes
group: Gateway
---
- **Memory leak with Google AI and Vertex fixed.** Each request to `/ai` or `/v1` for a Google AI or Vertex LLM left a connection object and 4 goroutines in memory until the process was restarted, about 33 MB per 1,000 requests. Chat sessions and data source searches with these vendors did the same. This affected Studio and the Microgateway. The clients are now released after use.
