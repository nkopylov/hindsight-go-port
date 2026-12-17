"""N2, bank arm only: two claim transactions put two consolidations of one bank into 'processing'."""

import os
import sys

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import n2_claim_race  # noqa: E402
import rig  # noqa: E402


async def main(scratch):
    async with rig.Rig(scratch) as r:
        state = n2_claim_race.hold_claims(r)
        ok, obs = await n2_claim_race.arm(r, state, "bank")
    return rig.result("N2-bank", ["Q1cn.BankSerial"], ok, r, obs, "two consolidations of one bank run at once")


if __name__ == "__main__":
    sys.exit(rig.run(main))
