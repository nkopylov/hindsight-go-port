"""MCP tool helpers for plan P5.27, on the production freeze (fastmcp 4.2.6, pydantic 2.14).

mcptools.trigger_patch  a tools/call argument object of create_mental_model, update_mental_model,
                        create_page or update_page_node through argument validation (mcpargs.validate),
                        then _mental_model_trigger_patch with that tool's shorthands. Returns
                        {"refused": true}, {"patch": <dict or None>} or {"error": [class, str(e)]}.
mcptools.page_tree      json.dumps(_page_tree_json(nodes)), or {"error": [class, str(e)]}.
"""

import json

from ns_mcpargs import _adapter, _norm, _tolerant
from oracle_fns import _arg, _hs, fn


def _wrap(f):
    try:
        return f()
    except Exception as e:  # noqa: BLE001 - the class and text are what the oracle compares
        return {"error": [type(e).__name__, str(e)]}


@fn("mcptools.trigger_patch")
def _trigger_patch(a):
    from fastmcp.tools import function_tool

    tool_name = _arg(a, "tool", str)
    tool, adapter = _adapter("multi", tool_name)
    try:
        kw = function_tool._validate_input(adapter, _tolerant(tool, _arg(a, "arguments", dict)), strict=None)
    except Exception:  # noqa: BLE001 - any refusal counts
        return {"refused": True}
    mt = _hs("mcp_tools")
    if tool_name.endswith("mental_model"):
        f = lambda: mt._mental_model_trigger_patch(  # noqa: E731
            kw["trigger"], tags_match=kw["tags_match"], refresh_after_consolidation=kw["trigger_refresh_after_consolidation"]
        )
    else:
        f = lambda: mt._mental_model_trigger_patch(  # noqa: E731
            kw["trigger"], refresh_after_consolidation=kw["refresh_after_consolidation"]
        )
    return _wrap(lambda: {"patch": _norm(f())})


@fn("mcptools.page_tree")
def _page_tree(a):
    nodes = _arg(a, "nodes", list)
    return _wrap(lambda: {"ok": json.dumps(_hs("mcp_tools")._page_tree_json(nodes))})


def seeds():
    nodes = [
        {"id": "k0", "kind": "folder", "name": "Ops", "parent_id": None},
        {"id": "k1", "kind": "page", "name": "Deploys", "parent_id": "k0", "mental_model_id": "mm-1", "tags": ["ops"],
         "trigger": {"refresh_after_consolidation": True}, "is_stale": False},
        {"id": "k2", "kind": "page", "name": "Привет", "parent_id": "missing"},
    ]
    return [
        ("mcptools.trigger_patch", {"tool": "create_mental_model", "arguments": {"name": "n", "source_query": "q",
                                    "trigger": {"mode": "delta"}, "trigger_refresh_after_consolidation": True}}, "ok"),
        ("mcptools.trigger_patch", {"tool": "update_mental_model", "arguments": {"mental_model_id": "mm-1",
                                    "trigger": {"refresh_after_consolidation": True, "refresh_cron": "0 3 * * *"}}}, "ok"),
        ("mcptools.trigger_patch", {"tool": "update_page_node", "arguments": {"node_id": "kp-1", "refresh_after_consolidation": False}}, "ok"),
        ("mcptools.trigger_patch", {"tool": "create_page", "arguments": {"name": "n", "source_query": "q", "trigger": {"fact_types": ["bad"]}}}, "ok"),
        ("mcptools.page_tree", {"nodes": nodes}, "ok"),
        ("mcptools.page_tree", {"nodes": []}, "ok"),
    ]

