# SPDX-License-Identifier: AGPL-3.0-or-later
"""Pinned membership/scoping decisions on throwaway in-memory rows only."""
from __future__ import annotations

import ast
import hashlib
import json
import sqlite3
import sys
from contextlib import contextmanager
from dataclasses import dataclass, field
from pathlib import Path
from types import SimpleNamespace

PINS = {
    "permission_catalog": "d682f1416efeb713519a3c07ad94ba3e7111d00615f3ab0f551da3c963903a86",
    "builtin": "309fd1d925fe5a6a8733243aa6df7b38be0c0eda2cf736331f489d61e2585cee",
    "model": "a4bb39cadd55d423665f973bbaa13df80adb7e12aa475e195c7910fd34277199",
    "scope": "96e2219a4b4a6af74c9a5a4d9f82403031d5d4b6735e37796dbf476051075716",
    "repository": "b997fd63c3b8849c4657afc9731cf12e2c499d482d50c4f0b3722034d9c8d102",
    "role_rules": "6da7c425da18ccf0f34275db8b13eabe66f72c5bdf5414fb2157d6a34f1063f9",
    "team_roles": "985993d27b02cc9e62e248a253b2b90e59ee88f7781263f870c145b1213334a3",
    "principal": "fe14ff2ae4cce0b088b9685da6938d0082bb1acabfceb6abe10d4474a1b6ebf2",
}


class ValidationError(Exception):
    def __init__(self, message, **fields):
        super().__init__(message)


class TeamNotFoundError(ValidationError):
    pass


class TeamConflictError(ValidationError):
    pass


class FixtureAccessStore:
    def __init__(self, store):
        self.store = store

    def grants_of(self, account_id):
        return [("environment", 111, "operator")] if account_id == 8 else []

    def project_of_environment(self, env):
        return 11 if env == 111 else None


def load(directory):
    trees = {}
    for name, expected in PINS.items():
        b = (directory / (name + ".py")).read_bytes()
        assert hashlib.sha256(b).hexdigest() == expected, name
        trees[name] = ast.parse(b)

    def name_node(module, name):
        for node in ast.walk(trees[module]):
            if isinstance(node, (ast.ClassDef, ast.FunctionDef)) and node.name == name:
                return node
            if isinstance(node, ast.Assign) and any(isinstance(x, ast.Name) and x.id == name for x in node.targets):
                return node
            if isinstance(node, ast.AnnAssign) and isinstance(node.target, ast.Name) and node.target.id == name:
                return node
        raise KeyError((module, name))

    ns = dict(__name__=__name__, dataclass=dataclass, field=field, ValidationError=ValidationError,
              TeamNotFoundError=TeamNotFoundError, TeamConflictError=TeamConflictError,
              SCOPE_TEAM="team", SCOPE_PROJECT="project", SCOPE_ENVIRONMENT="environment",
              AccessStore=FixtureAccessStore, now=lambda: 1740000000.125)
    selections = {
        "permission_catalog": ("Permission",),
        "builtin": ("P", "VIEWER", "OPERATOR", "ADMIN", "SECURITY", "AUDITOR", "ADMIN_STANDARD"),
        "model": ("_INSTANCE_VIEWER", "_INSTANCE_OPERATOR", "_INSTANCE_ADMIN", "_INSTANCE_SECURITY", "_INSTANCE_AUDITOR",
                  "TEAM_ROLE_VIEWER", "TEAM_ROLE_OPERATOR", "TEAM_ROLE_ADMIN", "TEAM_ROLE_OWNER",
                  "TEAM_ROLES", "INSTANCE_WIDE_ROLES", "INSTANCE_ONLY_ROLES",
                  "validate_team_role", "refuse_instance_only_member", "Membership"),
        "scope": ("Scope",),
        "repository": ("_membership", "_MEMBER_SELECT", "memberships_of", "list_members", "_account",
                       "add_member", "member", "remove_member", "_refuse_last_owner", "active_team", "scope_for"),
        "role_rules": ("team_basis",),
        "principal": ("permissions_of",),
        "team_roles": ("TENANT_PERMISSIONS", "TEAM_VIEWER", "TEAM_OPERATOR", "TEAM_ADMIN", "TEAM_OWNER",
                       "TEAM_ROLE_PERMISSIONS", "_NOTHING", "permissions_for_team_role", "instance_permissions_of",
                       "_held_at", "permissions_at"),
    }
    # This one reference module declares P = Permission. Other extracted
    # definitions use it, but no access payload is accepted from the caller.
    header = ast.parse("from __future__ import annotations").body
    body = [name_node(mod, name) for mod, names in selections.items() for name in names]
    code = ast.fix_missing_locations(ast.Module(body=header+body, type_ignores=[]))
    exec(compile(code, "<pinned Noust membership AST>", "exec"), ns)
    return ns


ACCOUNTS = {
    1: ("active", ["viewer"]), 2: ("active", ["viewer"]), 3: ("active", ["viewer"]),
    4: ("active", ["admin"]), 5: ("active", ["auditor"]), 6: ("disabled", ["viewer"]),
    7: ("active", ["viewer", "security"]), 8: ("active", ["viewer"]), 9: ("active", ["viewer"]),
}
MEMBERS = [(1, 1, "owner"), (2, 1, "viewer"), (1, 2, "viewer"), (2, 3, "owner"), (1, 6, "owner")]


class Lab:
    def __init__(self, ns):
        self.ns = ns
        self.store = self
        self.conn = sqlite3.connect(":memory:")
        self.conn.row_factory = sqlite3.Row
        self.conn.executescript("""
            CREATE TABLE teams (id INTEGER PRIMARY KEY,slug TEXT UNIQUE);
            INSERT INTO teams VALUES (1,'west'),(2,'east');
            CREATE TABLE accounts(id INTEGER PRIMARY KEY,username TEXT UNIQUE,role TEXT,status TEXT);
            CREATE TABLE account_roles(account_id INTEGER,role TEXT,PRIMARY KEY(account_id,role));
            CREATE TABLE team_members(team_id INTEGER,account_id INTEGER,role TEXT,created_at REAL,
                                      created_by TEXT,PRIMARY KEY(team_id,account_id));
            CREATE TABLE account_active_team(account_id INTEGER PRIMARY KEY,team_id INTEGER);
        """)
        for i, (status, roles) in ACCOUNTS.items():
            self.conn.execute("INSERT INTO accounts VALUES (?,?,?,?)", (i, "fixture%d" % i, roles[0], status))
            self.conn.executemany("INSERT INTO account_roles VALUES (?,?)", [(i, x) for x in roles])
        self.conn.executemany("INSERT INTO team_members VALUES (?,?,?,1740000000.125,'fixture')", MEMBERS)
        self.conn.executemany("INSERT INTO account_active_team VALUES (?,?)", [(1,2),(2,1),(3,2)])
        self.conn.commit()

    def __getattr__(self, name):
        return self.ns[name].__get__(self)

    def _get_connection(self):
        return self.conn

    @contextmanager
    def _transaction(self):
        with self.conn:
            yield self.conn.cursor()

    def _rows(self, sql, params=()):
        return self.conn.execute(sql, params).fetchall()

    def require_team(self, slug):
        row = self.conn.execute("SELECT id,slug FROM teams WHERE slug=?", (slug,)).fetchone()
        if row is None:
            raise TeamNotFoundError("unknown fixture team")
        return SimpleNamespace(id=row["id"], slug=row["slug"])

    def list_teams(self):
        return [self.require_team(x) for x in ("west", "east")]

    def team_by_id(self, i):
        return next((t for t in self.list_teams() if t.id == i), None)

    def scoped(self, who):
        ns = self.ns
        status, roles = ACCOUNTS[who]
        row = self.scope_for(who, ns["team_basis"](roles, ns["INSTANCE_ONLY_ROLES"], roles[0]))
        role_permissions = {role: ns[name] for role, name in [
            ("viewer", "VIEWER"), ("admin", "ADMIN_STANDARD"), ("security", "SECURITY"), ("auditor", "AUDITOR"),
        ]}
        instance = set().union(*(role_permissions[r] for r in roles)) if status == "active" else set()
        env = {111: ns["TEAM_OPERATOR"]} if who == 8 else {}
        teams = {i: ns["permissions_for_team_role"](role) for i, role in row.team_roles.items()}
        ceiling = instance | set().union(*teams.values(), *env.values())
        payload = dict(permissions=ceiling, instance_permissions=instance, team_roles=row.team_roles,
                       scope_permissions=dict(team=teams, environment=env))
        return row, payload, status == "active"

    def observation(self, who, team):
        s, p, active = self.scoped(who)
        choice = self.active_team(who)
        env = 111 if team == 1 else 211
        ns = self.ns
        per = ns["permissions_at"](p, team) if active and s.sees_team(team) else set()
        app = ns["permissions_at"](p, team, 11 if team == 1 else 21, env) if active and (
            s.sees_placement(team, 11 if team == 1 else 21, env)
        ) else set()
        floor = p["instance_permissions"]
        return dict(team_role=s.team_roles.get(team, ""), active_team_id=choice.id if choice else 0,
                    team_read="teams.read" in per, team_manage="teams.manage" in per,
                    app_read="apps.read" in app, app_deploy="apps.deploy" in app,
                    instance_machine_manage="server.manage" in floor, instance_fleet_manage="fleet.manage" in floor)

    def change(self, request):
        actor, target, team = [request[name] for name in ("actor_id", "account_id", "team_id")]
        if actor not in ACCOUNTS or team not in {1,2}:
            return dict(allowed=False, reason="not_authorized_at_team")
        scope, payload, active = self.scoped(actor)
        if not active or not scope.sees_team(team) or "teams.manage" not in self.ns["permissions_at"](payload, team):
            return dict(allowed=False, reason="not_authorized_at_team")
        if target not in ACCOUNTS:
            return dict(allowed=False, reason="member_not_available")
        prior = self.observation(target, team)
        slug = "west" if team == 1 else "east"
        user = "fixture%d" % target
        try:
            if request["operation"] == "remove":
                self.remove_member(slug, user)
            else:
                if request["operation"] == "set":
                    self.member(slug, user)
                self.add_member(slug, user, request["role"], created_by="synthetic actor")
        except TeamNotFoundError:
            return dict(allowed=False, reason="member_not_available")
        except TeamConflictError:
            return dict(allowed=False, reason="last_usable_team_owner")
        except ValidationError as exc:
            reason = "instance_only_account" if "never join a team" in str(exc) else "invalid_input"
            return dict(allowed=False, reason=reason)
        after = self.observation(target, team)
        return dict(allowed=True, before=prior, after=after, reason="admitted" if prior != after else "unchanged")


def change(actor, team, target, op, role="", strict=""):
    return dict(request=dict(actor_id=actor, team_id=team, account_id=target, operation=op, role=role),
                stricter_go_reason=strict)


VECTORS = {
    "promote_revoke_scoped_owner": [
        change(1,1,2,"set"," OPERATOR "), change(1,1,2,"set","operator"),
        change(1,1,2,"remove"), change(1,1,2,"remove"),
        change(1,1,2,"set","viewer"), change(1,1,2,"upsert","viewer"),
    ],
    "owner_handoff_without_cross_team_changes": [
        change(1,1,2,"set","owner"), change(1,1,1,"set","viewer"),
        change(1,1,9,"upsert","operator"), change(2,1,1,"remove"),
    ],
    "foreign_team_and_environment_only": [
        change(1,2,3,"set","viewer"), change(8,1,2,"set","operator"),
        change(8,2,9,"upsert","viewer"), change(3,1,2,"set","owner"),
        change(123,1,2,"set","operator"), change(1,990,2,"set","operator"),
    ],
    "administrator_floor_and_independent_preferences": [
        change(4,2,9,"upsert","admin"), change(9,2,1,"set","operator"),
        change(4,2,1,"set","operator"), change(4,2,9,"remove"), change(4,1,9,"upsert","viewer"),
        change(4,1,9,"remove"),
    ],
    "instance_only_unavailable_targets": [
        change(1,1,5,"upsert","viewer"), change(1,1,7,"upsert","viewer"),
        change(1,1,999,"upsert","viewer"), change(5,1,2,"set","operator"),
        change(6,1,2,"set","operator"), change(7,1,2,"set","operator"),
        change(1,1,2,"set","unknown"),
    ],
    "last_stored_owner": [change(3,2,3,"set","viewer"), change(3,2,3,"remove")],
    "last_active_owner_cannot_leave": [
        change(1,1,1,"remove",strict="last_usable_team_owner")
    ],
    "last_active_owner_cannot_be_demoted": [
        change(4,1,1,"set","viewer",strict="last_usable_team_owner")
    ],
    "no_new_disabled_members": [
        change(4,2,6,"upsert","viewer",strict="target_not_active")
    ],
    "can_remove_disabled_owner_without_lockout": [
        change(1,1,6,"remove"), change(1,1,1,"remove")
    ],
    "environment_grant_is_not_changed_by_membership_revocation": [
        change(1,1,8,"upsert","viewer"), change(1,1,8,"remove"),
        change(1,1,8,"set","owner"),
    ],
    "foreign_active_preference_survives": [
        change(1,1,2,"set","owner"), change(2,1,1,"remove"),
        change(2,1,8,"upsert","viewer"),
    ],
}


if __name__ == "__main__":
    ns = load(Path(sys.argv[1]))
    out = []
    for name, rows in VECTORS.items():
        lab = Lab(ns)
        try:
            for x in rows:
                x["python"] = lab.change(x["request"])
        finally:
            lab.conn.close()
        out.append(dict(name=name, steps=rows))
    print(json.dumps(out, sort_keys=True, separators=(",", ":")))
