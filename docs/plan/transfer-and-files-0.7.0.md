# v0.7.0: moving banks, attachments and files

Three features that Hindsight 1.4.0 has switched on by default and the port lacks. An earlier draft of this plan ran
the port beside Hindsight's Python server instead. That would have been a bridge to throw away later, so the
features are ported first.

## What is added

| Part | Routes, tasks, commands |
|---|---|
| Export, import, clone | 5 transfer routes and `files/download`; 5 task types; `hindsight-admin export-bank`, `import-bank` |
| Attachments, images for the model | images in retain requests, for every ported LLM provider; the attachment route; attachments in recall, reflect and pages |
| File upload | `files/retain`; the task `file_convert_retain`; the parsers `markitdown`, `iris`, `llama_parse` |

Not in this release: S3, Google and Azure file storage, and knowledge banks.

## Order

1. A store for files in Postgres, in Hindsight's own layout. All three parts need it.
2. The three parts side by side, each on its own branch.
3. Merge them into `release/v0.7.0` and check the whole.

## When it is done

- An archive written by either server imports into the other, with the same rows apart from ids and times.
- The same request with an image gives the same model request, rows and answers on both servers.
- A task queued by one server can be run by the other.
- A retain without attachments sends the same model request and stores the same rows as in v0.6.0.
- Of Hindsight's 569 system tests, the 455 that pass today still pass, and so do the 35 for transfer, attachments
  and files that do not need a Python extension.
- The server is still one static binary, and v0.6.0's speed and memory hold for requests without files.

## Risks

- **Extracted text.** Hindsight converts files with `markitdown`, a Python library. The Go converter is compared with
  it on a set of test files; PDF layout will differ, and so can the facts drawn from it. The differences are measured
  and documented by file type.
- **Large and hostile files.** Conversion has limits on time and memory and must not take the worker down.
- **Archives** follow Hindsight's format version and have to be checked again with each Hindsight release.
