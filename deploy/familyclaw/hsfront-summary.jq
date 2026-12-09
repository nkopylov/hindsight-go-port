# jq -s -r -f hsfront-summary.jq < hsfront JSON lines: counts per serving side, 5xx, replays, pinned routes and errors.
def count_by(f): group_by(f) | map("\(.[0] | f)\t\(length)") | .[];
"requests\t\(length)",
(map(select(.side != null)) | count_by(.side) | "side_" + .),
"status_5xx\t\(map(select(.status >= 500)) | length)",
(map(select(.status >= 500)) | count_by("\(.side) \(.status) \(.route)") | "5xx " + .),
"replays\t\(map(select(.go_status == 501)) | length)",
(map(select(.go_status == 501)) | count_by(.route) | "replay " + .),
(map(select(.reason == "pinned")) | count_by(.route) | "pinned " + .),
(map(select(.side == "go")) | count_by(.route) | "go " + .),
(map(select(.error != null and .error != "")) | count_by(.error) | "error " + .)
