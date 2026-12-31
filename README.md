# VitalFork

VitalFork replays a fictional patient's chart using only what was known at each moment, then forks it into five temporary Fly.io Sprites that each investigate a different explanation for why the patient is getting worse.

**Fictional data only. Not for patient care.**

## Built with

- **Go** for the service and embedded dashboard, with SQLite for saved runs
- **Fly.io Sprites** for the main agent and its five workers
- **OpenAI** (Sprites connector) for the five reviews and the summary
- **Pinecone** (Sprites connector) for finding similar patient timelines

## Run

Requires Go 1.27.5, Node, npm, Make and sqlite3.

```sh
make build    # build the dashboard and the Go program
make test     # run the tests
make deploy   # deploy to Fly.io
```

`make deploy` needs a signed-in Fly CLI and an existing `vital-agent` Sprite with both connectors. It uses paid services, clears the saved runs and makes the app's URL private.
