# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: Apache-2.0

"""Render the optional gateway with Helm and check its export and memory defaults."""

import subprocess
import unittest
from pathlib import Path

CHART = Path(__file__).resolve().parents[1] / "deployments/helm/fleet-intelligence-agent"


class GatewayTests(unittest.TestCase):
    def render(self, template, *overrides):
        return subprocess.check_output([
            "helm", "template", "test", str(CHART), "--show-only", f"templates/{template}.yaml",
            "--set", "otelGateway.enabled=true",
            "--set", "otelGateway.enroll.existingSecret=test-secret",
            "--set", "otelGateway.enroll.endpoint=https://example.test/enroll",
            "--set", "otelGateway.backendEndpoint=https://example.test",
            *overrides,
        ], text=True)

    def test_backend_export(self):
        config = self.render("otel-gateway-configmap").split("otlp_http/backend:", 1)[1]
        self.assertIn("X-Agent-Mode: direct-inventory-write", config)
        self.assertIn("force_attempt_http2: false", config)
        queue = config.split("sending_queue:", 1)[1].split("service:", 1)[0]
        for setting in ("enabled: true", "num_consumers: 16", "sizer: bytes",
                        "queue_size: 201326592", "block_on_overflow: false"):
            self.assertIn(setting, queue)

    def test_gateway_memory(self):
        deployment = self.render("otel-gateway-deployment")
        self.assertIn("memory: 1Gi", deployment)
        self.assertIn("memory: 256Mi", deployment)
        custom = self.render("otel-gateway-deployment", "--set", "otelGateway.resources.limits.memory=2Gi")
        self.assertIn("memory: 2Gi", custom)


if __name__ == "__main__":
    unittest.main()
