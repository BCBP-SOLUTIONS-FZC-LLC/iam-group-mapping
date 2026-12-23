#!/usr/bin/env python3
"""
mock-catalog-roles.py — Lightweight mock for CAT-I3 /api/v1/internal/roles.

Serves the fixed platform roles + TENANT_CUSTOM company roles that the
seed script inserted into catalog_admin. Replaces the Docker catalog-admin
image (which lacks migration 000005) for local GM-5 testing.

Usage:
    python3 scripts/mock-catalog-roles.py          # port 8084 (default)
    PORT=8086 python3 scripts/mock-catalog-roles.py

Stop with Ctrl+C.
"""

import json, os
from http.server import BaseHTTPRequestHandler, HTTPServer
from urllib.parse import urlparse, parse_qs

TENANT_CUSTOM = "aaaa0004-0001-0001-0001-000000000004"

# Fixed platform roles (tenant_id = null, matches 04-catalog-roles.sh UUIDs)
PLATFORM_ROLES = [
    {"id": "00000001-0001-0001-0001-000000000001", "name": "tenant_owner",      "display_name": "Tenant Owner",      "tenant_id": None,  "requires_mfa": True,  "is_active": True, "is_assignable": True},
    {"id": "00000001-0001-0001-0001-000000000002", "name": "tenant_admin",      "display_name": "Tenant Admin",      "tenant_id": None,  "requires_mfa": True,  "is_active": True, "is_assignable": True},
    {"id": "00000001-0001-0001-0001-000000000003", "name": "tender_admin",      "display_name": "Tender Admin",      "tenant_id": None,  "requires_mfa": False, "is_active": True, "is_assignable": True},
    {"id": "00000001-0001-0001-0001-000000000004", "name": "director",          "display_name": "Director",          "tenant_id": None,  "requires_mfa": True,  "is_active": True, "is_assignable": True},
    {"id": "00000001-0001-0001-0001-000000000005", "name": "managing_director", "display_name": "Managing Director", "tenant_id": None,  "requires_mfa": True,  "is_active": True, "is_assignable": True},
    {"id": "00000001-0001-0001-0001-000000000006", "name": "member",            "display_name": "Member",            "tenant_id": None,  "requires_mfa": False, "is_active": True, "is_assignable": False},
]

# Custom tenant roles (only visible to TENANT_CUSTOM)
TENANT_CUSTOM_ROLES = [
    {"id": "00000002-0001-0001-0001-000000000001", "name": "site_manager",          "display_name": "Site Manager",          "tenant_id": TENANT_CUSTOM, "requires_mfa": False, "is_active": True, "is_assignable": True},
    {"id": "00000002-0001-0001-0001-000000000002", "name": "project_coordinator",   "display_name": "Project Coordinator",   "tenant_id": TENANT_CUSTOM, "requires_mfa": False, "is_active": True, "is_assignable": True},
]

def roles_for_tenant(tenant_id: str) -> list:
    roles = list(PLATFORM_ROLES)
    if tenant_id == TENANT_CUSTOM:
        roles += TENANT_CUSTOM_ROLES
    return roles


class Handler(BaseHTTPRequestHandler):
    def log_message(self, fmt, *args):
        print(f"[mock-catalog] {self.address_string()} - {fmt % args}")

    def send_json(self, status: int, body: dict):
        data = json.dumps(body).encode()
        self.send_response(status)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(data)))
        self.end_headers()
        self.wfile.write(data)

    def do_GET(self):
        parsed = urlparse(self.path)

        if parsed.path == "/healthz":
            self.send_json(200, {"status": "ok", "service": "mock-catalog-roles"})
            return

        if parsed.path == "/api/v1/internal/roles":
            qs = parse_qs(parsed.query)
            tenant_id = (qs.get("tenant_id") or [""])[0]
            roles = roles_for_tenant(tenant_id)
            # Strip is_assignable — not in the wire shape catalogRoleResponse reads
            wire = [
                {
                    "id":           r["id"],
                    "name":         r["name"],
                    "display_name": r["display_name"],
                    "tenant_id":    r["tenant_id"],
                    "requires_mfa": r["requires_mfa"],
                    "is_active":    r["is_active"],
                }
                for r in roles
            ]
            self.send_json(200, {"roles": wire})
            return

        self.send_json(404, {
            "errorCode": "ROUTE_NOT_FOUND",
            "detail":    f"No route matches {parsed.path}",
            "status":    404,
        })


if __name__ == "__main__":
    port = int(os.environ.get("PORT", 8084))
    server = HTTPServer(("0.0.0.0", port), Handler)
    print(f"[mock-catalog] listening on :{port}")
    print(f"[mock-catalog] GET /api/v1/internal/roles?tenant_id=<uuid>")
    print(f"[mock-catalog] GET /healthz")
    print(f"[mock-catalog] Ctrl+C to stop")
    try:
        server.serve_forever()
    except KeyboardInterrupt:
        print("\n[mock-catalog] stopped")
