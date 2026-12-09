from common import agent

EXPECT = {
    "requests": ["Call `search_observations` now", "Call `recall` now"],
    "responses": ["p5-r20"],
    "trace": [
        ["reflect_closing", "answer='Nothing in this bank says what anyone grows.'"],
    ],
}


def install(stubs):
    agent(stubs, answer="Nothing in this bank says what anyone grows.", query="grow")
