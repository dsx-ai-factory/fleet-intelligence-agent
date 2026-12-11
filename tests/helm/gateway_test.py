# SPDX-FileCopyrightText: Copyright (c) 2026, NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: Apache-2.0
"""Contract checks for the Helm gateway's default and compatibility modes."""
import subprocess
import re
import unittest
from pathlib import Path

CHART = Path(__file__).resolve().parents[2] / "deployments/helm/fleet-intelligence-agent"


def render(*values):
    cmd = ["helm", "template", "test", str(CHART)]
    for value in values:
        cmd.extend(["--set", value])
    return subprocess.run(cmd, text=True, capture_output=True, check=True).stdout


class GatewayChartTest(unittest.TestCase):
    def test_automatic_gateway_reuses_enrollment_secret(self):
        out = render("enroll.enabled=true", "enroll.endpoint=https://example.com/", "enroll.tokenSecretName=agent-secret", "enroll.tokenSecretKey=custom-key")
        self.assertIn('value: "https://example.com/v1/agent/enroll"', out)
        self.assertIn('value: "https://example.com/api/v1/health"', out)
        self.assertIn('secretName: "agent-secret"', out)
        self.assertIn('- key: "custom-key"', out)
        self.assertIn('sak_token_file: /var/run/fleetint-gateway-token/token', out)
        self.assertIn('name: FLEETINT_COLLECTOR_ENDPOINT', out)
        self.assertNotIn('kind: Secret', out)

    def test_without_enrollment_or_with_explicit_opt_out(self):
        for out in (render(), render("enroll.enabled=true", "enroll.endpoint=https://example.com", "enroll.tokenSecretName=agent-secret", "otelGateway.enabled=false")):
            self.assertNotIn('name: FLEETINT_COLLECTOR_ENDPOINT', out)
            self.assertNotIn('kind: Deployment', out)

    def test_explicit_gateway_remains_supported(self):
        out = render("otelGateway.enabled=true", "otelGateway.enroll.existingSecret=gateway-secret", "otelGateway.enroll.endpoint=https://example.com/enroll", "otelGateway.backendEndpoint=https://example.com/health")
        self.assertIn('value: "https://example.com/enroll"', out)
        self.assertIn('value: "https://example.com/health"', out)
        self.assertIn('secretName: "gateway-secret"', out)
        self.assertIn('- key: sak-token', out)

    def test_inline_enrollment_token_creates_gateway_secret(self):
        out = render("enroll.enabled=true", "enroll.endpoint=https://example.com/api/v1/health/metrics", "enroll.tokenValue=example-token")
        self.assertIn('value: "https://example.com/v1/agent/enroll"', out)
        self.assertIn('sak-token: "example-token"', out)

    def test_explicit_gateway_secret_has_precedence(self):
        out = render("enroll.enabled=true", "enroll.endpoint=https://example.com", "enroll.tokenSecretName=agent-secret", "otelGateway.enroll.existingSecret=gateway-secret")
        self.assertIn('secretName: "gateway-secret"', out)
        self.assertIn('- key: sak-token', out)

    def test_custom_collector_endpoint_is_not_duplicated(self):
        out = render("enroll.enabled=true", "enroll.endpoint=https://example.com", "enroll.tokenSecretName=agent-secret", "env.FLEETINT_COLLECTOR_ENDPOINT=http://custom-gateway:4318")
        agent = out.split('      containers:\n        - name: fleet-intelligence-agent\n', 1)[1].split('\n---', 1)[0]
        self.assertEqual(1, agent.count('name: FLEETINT_COLLECTOR_ENDPOINT'))
        self.assertIn('value: "http://custom-gateway:4318"', agent)

    def test_gateway_secret_checksum_only_for_chart_managed_secret(self):
        external = render("enroll.enabled=true", "enroll.endpoint=https://example.com", "enroll.tokenSecretName=agent-secret")
        managed = render("enroll.enabled=true", "enroll.endpoint=https://example.com", "enroll.tokenValue=example-token")
        rotated = render("enroll.enabled=true", "enroll.endpoint=https://example.com", "enroll.tokenValue=rotated-token")
        self.assertNotIn('checksum/sak-secret:', external)
        first = re.search(r'checksum/sak-secret: (\S+)', managed)
        second = re.search(r'checksum/sak-secret: (\S+)', rotated)
        self.assertIsNotNone(first)
        self.assertIsNotNone(second)
        self.assertNotEqual(first.group(1), second.group(1))

    def test_invalid_automatic_endpoint_fails_closed(self):
        with self.assertRaises(subprocess.CalledProcessError):
            render("enroll.enabled=true", "enroll.endpoint=https://example.com?bad=query", "enroll.tokenSecretName=agent-secret")


if __name__ == "__main__":
    unittest.main()
