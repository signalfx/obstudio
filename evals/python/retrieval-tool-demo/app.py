import argparse
from contextlib import closing
import json
import sqlite3


DOCUMENTS = [
    ("logging", "OpenTelemetry logs retain request context."),
    ("tracing", "OpenTelemetry spans describe application operations."),
    ("refunds", "Refund requests require the original order number."),
]


def retrieve_documents(query: str) -> list[tuple[str, str]]:
    with closing(sqlite3.connect(":memory:")) as database:
        database.execute("CREATE TABLE documents (id TEXT, content TEXT)")
        database.executemany("INSERT INTO documents VALUES (?, ?)", DOCUMENTS)
        return database.execute(
            "SELECT id, content FROM documents WHERE lower(content) LIKE ? ORDER BY id",
            (f"%{query.lower()}%",),
        ).fetchall()


def search_docs(query: str) -> dict:
    documents = retrieve_documents(query)
    return {"matches": len(documents), "top_score": 1.0 if documents else 0.0}


TOOLS = {"search_docs": search_docs}


def run_tool(name: str, query: str) -> dict:
    return TOOLS[name](query)


def answer_question(query: str) -> dict:
    result = run_tool("search_docs", query)
    return {"answer": f"Found {result['matches']} matching documents.", "tool_result": result}


if __name__ == "__main__":
    parser = argparse.ArgumentParser()
    parser.add_argument("query")
    print(json.dumps(answer_question(parser.parse_args().query)))
