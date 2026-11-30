"""skyplane-sim: a simplified simulation of Skyplane's data-transfer core.

Ported from the skyplane open-source project (https://github.com/skyplane-project/skyplane),
module skyplane/gateway/: operator pipeline, ChunkStore, multi-TCP-connection parallel
sending, HTTP control API. No planning solver; the relay VM topology is fully driven by
the config file (>= 1 VM).
"""

__version__ = "0.1.0"