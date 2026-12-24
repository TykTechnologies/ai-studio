# Embedded tiktoken vocabularies

OpenAI's BPE rank files, unchanged, for `tiktokenbpe.Embedded`.

| File | Source | SHA-256 |
|---|---|---|
| `o200k_base.tiktoken` | https://openaipublic.blob.core.windows.net/encodings/o200k_base.tiktoken | `446a9538cb6c348e3516120d7c08b09f57c36495e2acfffe59a5bf8b0cfb1a2d` |
| `cl100k_base.tiktoken` | https://openaipublic.blob.core.windows.net/encodings/cl100k_base.tiktoken | `223921b76ee99bde995b7ff738513eef100fb51d18c93597a113bcffe865b2a7` |

The hashes are the ones OpenAI's tiktoken checks its downloads against
(`tiktoken_ext/openai_public.py`).

License: MIT, Copyright (c) 2022 OpenAI, Shantanu Jain; `LICENSE` is a copy
of the license in https://github.com/openai/tiktoken. The files are not in
that repository, but a maintainer confirmed that its license "applies to the
encoding files as well"
(https://github.com/openai/tiktoken/issues/92, 2023-04-05).

That answer predates `o200k_base`. OpenAI has also published every
`o200k_base` token, with the same rank, in the `tokenizer.json` of
https://huggingface.co/openai/gpt-oss-20b under Apache-2.0.
