from common import agent

EXPECT = {
    "requests": ["Call `search_observations` now", "Call `recall` now"],
    "responses": ["Nothing in this bank says what anyone grows.", "p5-r20"],
    "trace": [
        ["reflect_closing", "answer_length=44"],
    ],
}


def install(stubs):
    agent(stubs, answer="Nothing in this bank says what anyone grows.", query="grow")
