"""recall.* oracle functions and the phase-3 oracle registry (plan phase 3 P3.0; research note 05 §11 item 1).

PLANNED names the oracle functions phase-3 tasks add, the hindsight_api target each one calls and the task
that owns it. A task adds the body with @fn and seeds() rows here (or in the module its plan names) and drops
its PLANNED entry; recall.planned reports the rest. Functions phase 1 already serves (pyre.tokenize_query,
tags.where*, tags.fuzzy*, pyiso.*, pyfmt.*) are not repeated.
"""

import importlib
import json
import os
import subprocess
import sys

from oracle_fns import OracleArgError, _arg, fn

PLANNED = {
    "recall.reciprocal_rank_fusion": ("P3.1", "engine.search.fusion:reciprocal_rank_fusion"),
    "recall.interleave_fusion": ("P3.1", "engine.search.fusion:interleave_fusion"),
    "recall.cap_per_source": ("P3.1", "engine.search.fusion:cap_per_source"),
    "recall.boosted_rrf_score": ("P3.1", "engine.search.recall_boost:boosted_rrf_score"),
    "recall.additive_strategy_boost": ("P3.1", "engine.search.recall_boost:additive_strategy_boost"),
    "recall.trim_merged_candidates": ("P3.1", "engine.search.recall_boost:trim_merged_candidates"),
    "recall.parse_strategy_boosts": ("P3.1", "config:_parse_strategy_boosts"),
    "recall.compute_recency_decay": ("P3.2", "engine.search.reranking:compute_recency_decay"),
    "recall.spans_calendar_period": ("P3.2", "engine.search.reranking:_spans_calendar_period"),
    "recall.recency_for_unit": ("P3.2", "engine.search.reranking:_recency_for_unit"),
    "recall.apply_combined_scoring": ("P3.2", "engine.search.reranking:apply_combined_scoring"),
    "recall.apply_post_rerank_boost": ("P3.2", "engine.search.recall_boost:apply_post_rerank_boost"),
    "recall.select_facts_within_budget": ("P3.2", "engine.fact_budget:select_facts_within_budget"),
    "recall.select_source_facts_within_budget": ("P3.2", "engine.source_facts:select_source_facts_within_budget"),
    "recall.resolve_thinking_budget": ("P3.2", "engine.memory_engine:_resolve_thinking_budget"),
    "recall.resolve_reranker_max_candidates": ("P3.2", "engine.memory_engine:_resolve_reranker_max_candidates"),
    "recall.recall_scoring_now": ("P3.2", "engine.memory_engine:_recall_scoring_now"),
    "tags.filter_results_by_tags": ("P3.3", "engine.search.tags:filter_results_by_tags"),
    "tags.filter_results_by_tag_groups": ("P3.3", "engine.search.tags:filter_results_by_tag_groups"),
    "tags.match_group": ("P3.3", "engine.search.tags:_match_group"),
    "recall.select_with_temporal_coverage": ("P3.10", "engine.memories.pg.recall:_select_with_temporal_coverage"),
    "recall.temporal_spreading": ("P3.10", "engine.memories.pg.recall:retrieve_temporal_combined_sql"),
    "recall.graph_merge": ("P3.11", "engine.memories.pg.link_expansion:LinkExpansionRetriever.retrieve"),
    "temporal.analyze_staged": ("P3.12", "engine.query_analyzer:DateparserQueryAnalyzer.analyze"),
    "temporal.extract_period": ("P3.13", "engine.temporal_periods:extract_period"),
    "temporal.query_can_score": ("P3.13", "engine.query_analyzer:_query_can_score"),
    "temporal.date_match_score": ("P3.13", "engine.query_analyzer:_date_match_score"),
    "temporal.is_embedded_cjk_dateparser_match": ("P3.13", "engine.temporal_periods:is_embedded_cjk_dateparser_match"),
    "temporal.best_language": ("P3.13", "engine.temporal_language_detection:best_language"),
    "recall.sanitize_text": ("P3.17", "engine.llm_wrapper:sanitize_text"),
    "recall.entity_map_from_results": ("P3.18", "engine.memory_engine:_entity_map_from_results"),
}

_FACT_TYPES = (
    "import json\n"
    "from hindsight_api.engine.response_models import VALID_RECALL_FACT_TYPES\n"
    "print('\\n' + json.dumps(list(VALID_RECALL_FACT_TYPES)))\n"
)


def _resolves(target):
    mod, _, attr = target.partition(":")
    try:
        obj = importlib.import_module("hindsight_api." + mod)
        for part in attr.split("."):
            obj = getattr(obj, part)
    except (ImportError, AttributeError):
        return False
    return callable(obj)


@fn("recall.planned")
def _planned(a):
    return [
        {"name": name, "task": task, "target": target, "resolves": _resolves(target)}
        for name, (task, target) in sorted(PLANNED.items())
    ]


@fn("recall.default_fact_types")
def _default_fact_types(a):
    """list(VALID_RECALL_FACT_TYPES) in a child interpreter under PYTHONHASHSEED=hash_seed (this server's -I ignores it)."""
    seed = _arg(a, "hash_seed", int, 0)
    if not 0 <= seed <= 4294967295:
        raise OracleArgError("hash_seed must be in 0..4294967295")
    env = {k: v for k, v in os.environ.items() if not k.startswith("PYTHON")}
    env["PYTHONHASHSEED"] = str(seed)
    p = subprocess.run([sys.executable, "-s", "-P", "-c", _FACT_TYPES], env=env, capture_output=True, text=True, check=True)
    return json.loads(p.stdout.splitlines()[-1])


def seeds():
    return [
        ("recall.planned", {}, "ok"),
        ("recall.default_fact_types", {}, "ok"),
        ("recall.default_fact_types", {"hash_seed": 0}, "ok"),
        ("recall.default_fact_types", {"hash_seed": 2}, "ok"),
        ("recall.default_fact_types", {"hash_seed": -1}, "OracleArgError"),
    ]
