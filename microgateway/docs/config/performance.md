# Performance Tuning

The microgateway provides extensive performance tuning options for optimal throughput, latency, and resource utilization in production environments.

## Overview

Performance configuration areas:
- **Connection Pooling**: Database connection optimization
- **Caching Strategy**: In-memory caching for frequently accessed data
- **Request Processing**: Gateway timeout, size and concurrency limits
- **Analytics Performance**: Buffer and batch processing optimization
- **Resource Limits**: Go memory settings

## Database Performance

### Connection Pool Tuning
```bash
# High-concurrency settings
DB_MAX_OPEN_CONNS=50
DB_MAX_IDLE_CONNS=50
DB_CONN_MAX_LIFETIME=10m

# Low-concurrency settings
DB_MAX_OPEN_CONNS=10
DB_MAX_IDLE_CONNS=10
DB_CONN_MAX_LIFETIME=1h

# Monitor connection usage
mgw system metrics | grep db_connections_in_use
```

`DB_CONN_MAX_LIFETIME` applies to PostgreSQL only. SQLite connections are never recycled: they are handles on a local file, and a pool that opened together under load expired together, reopening every connection cold (seen as small request pile-ups every 5 minutes).

### Query Optimization
```bash
# Enable query performance monitoring
DB_LOG_LEVEL=info

# Database-specific optimizations
# PostgreSQL settings in postgresql.conf:
shared_buffers = 256MB      # 25% of RAM
effective_cache_size = 1GB  # 75% of RAM
checkpoint_completion_target = 0.9
wal_buffers = 16MB
random_page_cost = 1.1      # For SSD storage
```

## Cache Performance

### In-Memory Cache Tuning
```bash
# Cache size optimization
CACHE_ENABLED=true
CACHE_MAX_SIZE=10000        # Number of cache entries
CACHE_TTL=30m               # Cache time-to-live
CACHE_CLEANUP_INTERVAL=5m   # Cleanup frequency

# High-performance caching
CACHE_MAX_SIZE=50000
CACHE_TTL=15m
CACHE_CLEANUP_INTERVAL=2m

# Memory-conscious caching
CACHE_MAX_SIZE=1000
CACHE_TTL=1h
CACHE_CLEANUP_INTERVAL=15m
```

### Cache Strategy
```bash
# Cache what to optimize
# - Authentication tokens (high hit rate)
# - LLM configurations (frequently accessed)
# - Application settings (read-heavy)
# - Model pricing (rarely changes)

# Cache monitoring
mgw system metrics | grep cache_hit_ratio
mgw system metrics | grep cache_evictions_total
```

## Overload Protection

Past its CPU capacity, a gateway accepts requests faster than it can finish them. Each waiting request holds memory. Without a limit, the backlog grows until the process is killed for running out of memory, and that drops every request in flight.

The gateway sheds load before that happens:
- **When:** while Go memory (heap goal plus goroutine stacks) is above `OVERLOAD_MEMORY_THRESHOLD` (default 85%) of the memory limit.
- **How:** new proxy requests get `503` with `Retry-After: 1` and an OpenAI-shaped error (`code: "overloaded"`). The vendor SDKs retry that response automatically.
- **Recovery:** requests are admitted again once memory falls 5 points below the threshold.
- **What's exempt:** health, metrics, the management API and plugin endpoints are never refused.

The memory limit comes from the first of these that is set:
1. `OVERLOAD_MEMORY_LIMIT`
2. `GOMEMLIMIT`
3. the container's cgroup memory limit

**Set a container memory limit (or `OVERLOAD_MEMORY_LIMIT`) in production.** Without one, only the optional `MAX_INFLIGHT_REQUESTS` cap applies.

`MAX_INFLIGHT_REQUESTS` caps concurrent proxy requests. Streaming calls hold a slot for their whole duration, so size it for your longest streams. For example, 200 req/s of 60 s streams is 12,000 concurrent requests.

**Go runtime defaults.** The gateway's live heap is small (tens of MB), so at Go's default `GOGC=100` the collector ran about 20 times a second under load. A 4-vCPU edge running `GOGC=400` measured:
- sustained throughput up from ~7,100 to ~8,100 req/s
- p50 overhead at 7,500 req/s down from +2.8 ms to +0.6 ms
- no more one-window p99 spikes, where GC had drafted requests into ~100 ms mark assists
- a cost of 100–200 MB more memory

A fixed 400 is too much once the live heap is large: with thousands of streams in flight (live heap ~0.4 GB) it roughly doubled memory. So unless you set them, the gateway applies:
- an adaptive `GOGC`, re-read every second from the live heap, so the heap goal is about the live heap plus 256 MB: 400 for a small live heap, tapering to Go's default of 100 as it grows (reported as `microgateway_gogc`)
- a soft `GOMEMLIMIT` at 90% of the memory limit, when one is known, so the larger heap never outgrows the container

Shedding at 85% comes before the collector has to work hard near that soft limit. The applied values are logged at startup (`Go runtime tuning`).

Monitor it with:
- `microgateway_overload_shedding`
- `microgateway_overload_memory_bytes` and `microgateway_overload_memory_limit_bytes`
- `microgateway_overload_inflight_requests`
- `microgateway_overload_rejected_{memory,inflight}_total`

## Gateway Performance

### Request Processing
```bash
# Gateway timeout settings
GATEWAY_TIMEOUT=5m                # Calls that are not streamed
GATEWAY_STREAM_IDLE_TIMEOUT=5m    # Streams: longest silence from the vendor
GATEWAY_STREAM_MAX_DURATION=30m   # Streams: longest whole stream

# Size limits, in bytes
PROXY_MAX_REQUEST_BODY_BYTES=67108864
GATEWAY_MAX_RESPONSE_SIZE=52428800

# Limit of concurrent proxy requests (default 0: no limit)
MAX_INFLIGHT_REQUESTS=1000
```

Lower timeouts do not make answers faster. They only cut off slow ones.

**Memory for large answers.** Plan for the number of large answers the gateway handles at the same time. This is what one call added to the resident memory of a fresh Microgateway in our tests, with the default `GATEWAY_MAX_RESPONSE_SIZE` of 50 MiB:

| Answer | Added memory |
|---|---|
| Stream of 120 to 360 MiB | 310 to 430 MiB |
| Stream of 120 to 720 MiB that answers a non-streamed call | 380 to 810 MiB |
| Not streamed, over the limit | 130 MiB |
| Not streamed, 48 MiB | 180 MiB |
| Not streamed, 48 MiB, with a response plugin | 360 to 370 MiB |
| Not streamed, 48 MiB, with a guardrail on responses | 450 to 470 MiB |

If memory is short, lower `GATEWAY_MAX_RESPONSE_SIZE`. See [Large answers](../../../docs/site/docs/proxy.md#large-answers) for what that changes.

### HTTP Server Tuning
```bash
# HTTP server
READ_TIMEOUT=300s    # How long a client may take to send its request
WRITE_TIMEOUT=300s   # How long sending to the client may take
IDLE_TIMEOUT=60s     # How long an idle keep-alive connection stays open
```

## Analytics Performance

### Buffer Optimization
```bash
# High-throughput settings
ANALYTICS_BUFFER_SIZE=5000
ANALYTICS_FLUSH_INTERVAL=5s

# Balanced settings
ANALYTICS_BUFFER_SIZE=2000
ANALYTICS_FLUSH_INTERVAL=10s

# Low-resource settings
ANALYTICS_BUFFER_SIZE=500
ANALYTICS_FLUSH_INTERVAL=30s
```

### Batch Writes
```bash
# Analytics rows are written in one transaction per batch: when this many
# rows are waiting, or after this time
ANALYTICS_WRITER_BATCH_SIZE=500
ANALYTICS_WRITER_FLUSH_INTERVAL=100ms
```

## Memory Optimization

### Memory Allocation
```bash
# Go memory settings
GOGC=100                    # Default garbage collection target
GOGC=50                     # More aggressive GC (lower memory)
GOGC=200                    # Less aggressive GC (higher performance)

# Memory limits
GOMEMLIMIT=512MB            # Soft memory limit
GOMAXPROCS=4                # CPU cores to use
```

### Buffer Management
```bash
# Analytics buffers
ANALYTICS_BUFFER_SIZE=2000

# Cache memory
CACHE_MAX_SIZE=10000
```

## Network Performance

### gRPC (Hub-and-Spoke)
```bash
GRPC_MAX_CONCURRENT_STREAMS=1000
GRPC_MAX_MESSAGE_SIZE=16777216   # In bytes
```

## Performance Monitoring

### Key Performance Metrics
```bash
# Monitor performance metrics
curl http://localhost:8080/metrics | grep -E "(request_duration|throughput|latency)"

# Key metrics to monitor:
# - request_duration_seconds (histogram)
# - requests_per_second (gauge)
# - response_size_bytes (histogram)
# - concurrent_requests (gauge)
# - cache_hit_ratio (gauge)
# - database_query_duration_seconds (histogram)
```

### Performance Benchmarking
```bash
# Load testing with hey
go install github.com/rakyll/hey@latest

# Test health endpoint
hey -n 10000 -c 100 http://localhost:8080/health

# Test API endpoint (with auth)
hey -n 1000 -c 10 \
  -H "Authorization: Bearer $TOKEN" \
  http://localhost:8080/api/v1/llms

# Test LLM proxy (with auth)
hey -n 100 -c 5 \
  -H "Authorization: Bearer $APP_TOKEN" \
  -H "Content-Type: application/json" \
  -d '{"model":"gpt-3.5-turbo","messages":[{"role":"user","content":"test"}]}' \
  http://localhost:8080/llm/rest/gpt-3.5-turbo/chat/completions
```

### Resource Monitoring
```bash
# Monitor system resources
# CPU usage
top -p $(pgrep microgateway)

# Memory usage
ps aux | grep microgateway | awk '{print $6}'  # RSS memory

# File descriptors
lsof -p $(pgrep microgateway) | wc -l

# Network connections
netstat -an | grep :8080 | wc -l
```

## Performance Profiles

### High-Throughput Profile
```bash
# Optimized for maximum throughput
DB_MAX_OPEN_CONNS=100
DB_MAX_IDLE_CONNS=50
CACHE_MAX_SIZE=50000
CACHE_TTL=15m

ANALYTICS_BUFFER_SIZE=10000
ANALYTICS_FLUSH_INTERVAL=5s

GOGC=200                    # Less frequent GC
```

### Low-Latency Profile
```bash
# Optimized for minimum latency
CACHE_TTL=5m                # Shorter TTL for fresher data
ANALYTICS_REALTIME=true     # Immediate analytics processing

DB_MAX_OPEN_CONNS=25        # Fewer connections, faster access

GOGC=50                     # More frequent GC for lower latency
```

### Balanced Profile
```bash
# Balanced performance and resource usage
DB_MAX_OPEN_CONNS=25
CACHE_MAX_SIZE=10000
CACHE_TTL=30m

ANALYTICS_BUFFER_SIZE=2000
ANALYTICS_FLUSH_INTERVAL=10s

GATEWAY_TIMEOUT=5m

GOGC=100                    # Default GC settings
```

### Resource-Constrained Profile
```bash
# Optimized for low resource usage
DB_MAX_OPEN_CONNS=5
DB_MAX_IDLE_CONNS=5
CACHE_MAX_SIZE=500
CACHE_TTL=2h

ANALYTICS_BUFFER_SIZE=100
ANALYTICS_FLUSH_INTERVAL=60s

GOGC=50                     # Aggressive GC for memory efficiency
GOMEMLIMIT=256MB
```

## Performance Troubleshooting

### High Latency Issues
```bash
# Identify latency sources
mgw analytics summary 1 --format=json | jq '.data.average_latency'

# Check database query performance
mgw system metrics | grep db_query_duration

# Monitor LLM provider latency
mgw analytics events 1 --format=json | \
  jq '.data | group_by(.llm_id) | map({llm_id: .[0].llm_id, avg_latency: (map(.latency_ms) | add / length)})'

# Analyze slow requests
mgw analytics events 1 --format=json | \
  jq '.data[] | select(.latency_ms > 5000) | {endpoint, latency_ms, total_tokens}'
```

### High Memory Usage
```bash
# Monitor memory usage
ps aux | grep microgateway

# Check cache usage
mgw system metrics | grep cache_entries

# Monitor analytics buffer
mgw system metrics | grep analytics_buffer_size

# Garbage collection metrics
mgw system metrics | grep go_gc
```

### High CPU Usage
```bash
# Monitor CPU usage
top -p $(pgrep microgateway)

# Monitor analytics processing
mgw system metrics | grep analytics_processing_time

# Profile CPU usage
go tool pprof http://localhost:8080/debug/pprof/profile?seconds=30
```

### Database Performance Issues
```bash
# Monitor database connections
mgw system metrics | grep db_connections

# Check for connection pool exhaustion
mgw system metrics | grep db_connections_wait_count

# Analyze slow queries
tail -f /var/log/postgresql/postgresql.log | grep "slow query"

# Database connection debugging
DB_LOG_LEVEL=debug ./microgateway
```

## Performance Testing

### Load Testing Strategy
```bash
# Progressive load testing
# 1. Baseline test (low load)
hey -n 1000 -c 1 http://localhost:8080/health

# 2. Normal load test
hey -n 10000 -c 50 -H "Authorization: Bearer $TOKEN" \
  http://localhost:8080/api/v1/llms

# 3. Stress test (high load)
hey -n 50000 -c 200 -H "Authorization: Bearer $APP_TOKEN" \
  http://localhost:8080/llm/rest/gpt-3.5-turbo/chat/completions

# 4. Endurance test (sustained load)
hey -n 100000 -c 10 -q 100 \
  http://localhost:8080/health
```

### Performance Benchmarks
```bash
# Typical performance expectations:
# - Health endpoint: >10,000 RPS
# - Management API: >1,000 RPS  
# - LLM proxy: 500-2,000 RPS (depends on LLM latency)
# - Memory usage: 100-500MB (depends on cache and buffer sizes)
# - CPU usage: 10-30% under normal load

# Benchmark script
#!/bin/bash
echo "Microgateway Performance Benchmark"
echo "=================================="

# Health endpoint
echo "Health endpoint:"
hey -n 10000 -c 100 http://localhost:8080/health | grep "Requests/sec"

# Management API
echo "Management API:"
hey -n 1000 -c 10 -H "Authorization: Bearer $TOKEN" \
  http://localhost:8080/api/v1/llms | grep "Requests/sec"

# Resource usage
echo "Resource usage:"
ps aux | grep microgateway | awk '{print "CPU: " $3 "%, Memory: " $4 "%"}'
```

## Optimization Strategies

### CPU Optimization
```bash
# CPU-bound optimizations
GOMAXPROCS=4                # Match available CPU cores

# Reduce CPU overhead
ANALYTICS_REALTIME=false    # Use batch processing
CACHE_CLEANUP_INTERVAL=30m  # Less frequent cleanup
```

### Memory Optimization
```bash
# Memory-constrained optimizations
CACHE_MAX_SIZE=1000
ANALYTICS_BUFFER_SIZE=500
GOGC=50                     # Aggressive garbage collection
GOMEMLIMIT=512MB

# Monitor memory allocation
mgw system metrics | grep go_memstats
```

### I/O Optimization
```bash
# Database I/O optimization
DB_MAX_OPEN_CONNS=25
DB_CONN_MAX_LIFETIME=5m
```

## Scaling Configuration

### Horizontal Scaling
```bash
# Stateless configuration for horizontal scaling
# No session affinity required
# Database handles concurrent access
# Cache invalidation handled automatically

# Load balancer configuration
# - Health check: GET /health
# - Readiness check: GET /ready
# - Session affinity: None required
# - Load balancing algorithm: Round-robin or least-connections
```

### Vertical Scaling
```bash
# CPU scaling
GOMAXPROCS=auto             # Use all available cores

# Memory scaling
CACHE_MAX_SIZE=auto         # Scale with available memory
ANALYTICS_BUFFER_SIZE=auto  # Scale with memory

# Auto-scaling formulas
# CACHE_MAX_SIZE = (AVAILABLE_MEMORY_MB - 200) * 10
# ANALYTICS_BUFFER_SIZE = AVAILABLE_MEMORY_MB * 5
```

## Performance Monitoring

### Real-Time Monitoring
```bash
# Monitor key performance indicators
watch -n 1 'curl -s http://localhost:8080/metrics | grep -E "(request_duration|cache_hit|db_connections)"'

# Resource utilization
watch -n 1 'ps aux | grep microgateway | awk "{print \"CPU: \" \$3 \"%, Memory: \" \$6 \" KB\"}"'

# Request rates
watch -n 1 'mgw analytics summary 1 --format=json | jq ".data.requests_per_hour"'
```

### Performance Alerting
```bash
# Set up performance alerts
# Response time > 5 seconds
# Error rate > 5%
# Memory usage > 80%
# CPU usage > 90%
# Cache hit rate < 80%

# Example monitoring script
#!/bin/bash
LATENCY=$(mgw analytics summary 1 --format=json | jq '.data.average_latency')
if (( $(echo "$LATENCY > 5000" | bc -l) )); then
  echo "Performance Alert: High latency - ${LATENCY}ms"
fi

ERROR_RATE=$(mgw analytics summary 1 --format=json | jq '.data.failed_requests / .data.total_requests')
if (( $(echo "$ERROR_RATE > 0.05" | bc -l) )); then
  echo "Performance Alert: High error rate - ${ERROR_RATE}"
fi
```

## Environment-Specific Performance

### Development Performance
```bash
# Development optimizations
LOG_LEVEL=debug             # More verbose logging
ANALYTICS_REALTIME=true     # Immediate feedback
CACHE_TTL=5m               # Shorter cache for rapid development
DB_LOG_LEVEL=info          # Database query logging
```

### Production Performance
```bash
# Production optimizations
LOG_LEVEL=info
LOG_FORMAT=json
ANALYTICS_BUFFER_SIZE=5000
ANALYTICS_FLUSH_INTERVAL=30s
CACHE_MAX_SIZE=20000
CACHE_TTL=1h
DB_MAX_OPEN_CONNS=50
```

### High-Load Production
```bash
# High-load optimizations
DB_MAX_OPEN_CONNS=100
CACHE_MAX_SIZE=100000
ANALYTICS_BUFFER_SIZE=20000
GOGC=200
```

## Performance Best Practices

### Configuration Tuning
- Monitor key metrics during load testing
- Tune one parameter at a time
- Test configuration changes in staging first
- Document performance impact of changes
- Use appropriate profiles for your workload

### Resource Planning
- Plan for 2-3x expected peak load
- Monitor resource utilization trends
- Plan scaling before reaching limits
- Consider burst capacity requirements
- Account for background processing overhead

### Optimization Process
1. **Baseline**: Establish current performance metrics
2. **Identify Bottlenecks**: Use monitoring to find constraints
3. **Optimize**: Tune configuration for identified bottlenecks
4. **Test**: Validate performance improvements
5. **Monitor**: Continue monitoring after changes
6. **Iterate**: Repeat process for continuous optimization

---

Performance tuning ensures optimal microgateway operation under load. For monitoring setup, see [Monitoring Configuration](monitoring.md). For database optimization, see [Database Configuration](database.md).
