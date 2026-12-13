#!/usr/bin/env python3
"""Fails if docs/openapi.yaml and the routes registered in the server differ, or the spec has duplicate keys."""
import re, sys, yaml

class Strict(yaml.SafeLoader):
    pass

def mapping(loader, node, deep=False):
    keys = [loader.construct_object(k, deep=deep) for k, _ in node.value]
    dup = {k for k in keys if keys.count(k) > 1}
    if dup:
        raise ValueError(f"duplicate keys {dup} near line {node.start_mark.line + 1}")
    return yaml.SafeLoader.construct_mapping(loader, node, deep)

Strict.add_constructor(yaml.resolver.BaseResolver.DEFAULT_MAPPING_TAG, mapping)
norm = lambda p: re.sub(r"\{[^}]*\}", "{}", p)
api = yaml.load(open("docs/openapi.yaml"), Loader=Strict)
spec = {(m.upper(), norm(p)) for p, v in api["paths"].items() for m in v if m in ("get", "post", "put", "patch", "delete")}
src = open("backend/internal/server/server.go").read()
routes = {(r.split()[0], norm(r.split(" ", 1)[1].replace("/api/v1", "", 1)))
          for r in re.findall(r'"((?:GET|POST|PUT|PATCH|DELETE) /api/v1[^"]*)"', src)}
if spec != routes:
    print("only in spec:", sorted(spec - routes))
    print("only in server:", sorted(routes - spec))
    sys.exit(1)
print(f"openapi.yaml matches the server: {len(spec)} endpoints")
