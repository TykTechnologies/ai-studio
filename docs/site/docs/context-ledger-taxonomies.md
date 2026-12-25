# Context Ledger: Taxonomies and Classifier Model (Enterprise)

The [context ledger](./context-ledger.md) sorts the context of coding agent calls into categories, such as system prompt, file contents and command output. A **taxonomy** is the list of these categories. AI Studio comes with one. You can make your own from it, for example to split *User input* into *Bug report* and *Feature request*.

**Added categories are filled only by a classifier model.** That is a [decision model](./decision-models.md) that reads text from your developers' calls. Read [What the classifier gets](#what-the-classifier-gets) and [What it costs](#what-it-costs) before you choose one.

Everything on this page is for full administrators.

## How content gets its category

The Microgateway sorts each new block of content after the response was sent:

1. **Rules.** They look at the kind of the block, the name of its tool and the marks that coding agents put around the texts they add. They cost nothing, send nothing anywhere, and place almost everything. In our recordings of test sessions they placed every block.
2. **The classifier model, if you chose one.** It is asked about:
   - blocks the rules can't place, such as the result of a tool whose call is not in the request;
   - blocks that a rule placed in a category you added categories below. It chooses one of those or leaves the block where it is.

What nothing places is *Unclassified*.

**Without a classifier model you still get all of AI Studio's own categories.** You need one only for categories you add.

## Make your own taxonomy

Open **Settings → Context ledger** and choose **Manage taxonomies**.

1. **Fork.** Choose **Fork the current version** in the actions of a taxonomy. AI Studio's own taxonomy can't be changed, only forked. The fork starts as a draft with the same categories.
2. **Edit the draft.** Add categories, or change names and descriptions, then choose **Save draft**.
3. **Publish.** A published version can't be changed. For later changes, choose **Start a new version**.
4. **Use it.** Go back to **Settings → Context ledger**, choose the version under **Taxonomy version** and save. Publishing alone changes nothing.
5. **Push the configuration** to your Microgateways.

**A new version applies to new traffic.** Past sessions keep their categories, and nothing is sorted again. In a session that is running at the change, content that is already recorded keeps its category too.

With **Studio's own taxonomy, always its current version**, a later release of AI Studio can bring new categories. A fork doesn't get them.

### Tips for categories

- **Set "Part of".** Put an added category below the AI Studio category that its content is in today. The rules then choose the content, and the classifier only divides it. A category that is part of nothing gets only blocks the rules can't place, so it stays almost empty.
- **Write a description.** The classifier decides by the name and the description. Say what belongs in the category and what doesn't, in one or two sentences. Up to 500 characters are allowed, but you pay for all of them with every question.
- **The key is permanent.** The same key means the same category in every taxonomy, so figures from different versions can be compared.

### Limits

- A taxonomy has at most 255 categories.
- AI Studio's own categories can be renamed, but not removed, because the rules need them.
- **Categories below these are never filled,** as the classifier never gets their content: *Answers*, *Reasoning*, *Tool calls*, *Client metadata* and *Attachments*.

## Choose a classifier model

You need a model provider that:

- is active and has **no namespace**, so that every Microgateway has it;
- has a decision model as its **default model**. See [Supported providers](./decision-models.md#supported-providers).

Before you switch it on:

1. **Check the privacy scores of all your model providers.** They decide whose content the classifier may get. See the [warning about score 0](#privacy-scores).
2. **Add a [model price](./model-prices.md)** for the decision model. Without one there is no estimate and no cost.
3. **Set a budget** on the provider. The classifier stops when it is spent. This works only with a model price.

Then:

1. Open **Settings → Context ledger** and choose the provider under **Classifier model**.
2. Read the estimate. Set **Sample (%)** lower if it is too much.
3. Save, and push the configuration to your Microgateways.

To switch it off, choose **None**, save and push. The categories your classifier filled keep their past figures.

## What the classifier gets

**The classifier gets text from your developers' calls, including what they write.** The Microgateway sends it straight to the provider you chose. It doesn't go through AI Studio, and AI Studio still stores no content.

| Sent with each question | Never sent |
|---|---|
| The text of one block: at most 4 KB, that is the first 3 KB and the last 1 KB | The model's answers, reasoning and tool calls |
| The kind of the block, its role and the name of its tool | Images, documents and other attachments |
| The names, keys and descriptions of the categories to choose from | Client metadata |
| | The user, the App and the session |

- **The text itself can contain names or secrets,** as it is what the developer or the agent sent.
- It is the text after the filters and plugins of the agent's call. What they masked is masked here too. The filters and guardrails of the classifier's own provider are not applied.
- Of a tool definition, only the description is sent.
- How long the provider keeps the text is up to your contract with it.

### Privacy scores

**A classifier gets content only from calls to model providers whose privacy score is not higher than its own.** Other content is not sent. If the rules can't place it, it is listed as *Unclassified (privacy)*.

::: warning A privacy score of 0 lets everything through
A provider that was never given a score has the score 0. AI Studio counts it as the least sensitive, so **its content may go to any classifier**. The settings page lists these providers. Give each of them a score before you choose a classifier.
:::

**After you change a score, push the configuration.** Until then, Microgateways go by the old score and keep sending content that the new one rules out.

## What it costs

The settings page estimates the cost from what the ledger recorded in the last 7 days. **The estimate is a maximum:**

- It counts one question for every block. In fact, a Microgateway remembers its last 50,000 answers and doesn't ask twice about the same content.
- Calls that a classifier already got are added, so some content can count twice.
- It takes 4 bytes for a token, so the real number of tokens can differ.

There is no estimate if the ledger recorded nothing in that time or if the model has no price. The estimate uses the saved taxonomy version, so **save a new version first** and then look at the cost of the classifier.

### Example

This is an estimate with assumptions, not a measurement. 1,000 developers make 500 calls a day each. You add categories below *User input*, and about every call has one new block of it, with 600 tokens per question:

| Model | Input price per 1M tokens | A day | A day with a 10% sample |
|---|---|---|---|
| `gpt-6-luna` | $0.10 | $30 | $3 |
| `jev-latest` | $0.042 | $12.60 | $1.26 |

Without added categories the cost is close to zero, as the rules leave almost nothing open.

### Answers the Microgateways share

System prompts and tool definitions are the same in many sessions. AI Studio collects the classifier's answers about those it saw in at least 5 sessions within 24 hours, and gives them to the Microgateways, so that not each of them has to ask.

- **A running Microgateway gets new answers only with its next configuration.** They don't mark it as pending. Until then it asks once and remembers the answer. To hand them out sooner, push the configuration.
- Each namespace learns its own answers, so a block used in several is asked once per namespace.
- If the classifier leaves a block in its rule's category, that answer is not shared. Each Microgateway asks once.
- A new taxonomy version or another classifier LLM starts without answers, also if the LLM is from the same provider. If you keep the same LLM and only change its default model, the shared answers stay.

### Where the cost shows up

The calls count in the budget and the usage of the classifier's provider, and in total costs. They are nobody's usage: they don't appear under a user, an App, an agent type or a session.

### Sampling

With **Sample (%)** below 100, the classifier is asked about that share of the content. The content itself decides, so the same content is always in the sample or always out, on every Microgateway.

**Added categories then show less than there was.** The rest stays in the category they are part of. Don't read a sampled figure as a total.

## When the classifier is slow or down

**No request waits for the classifier,** and none fails because of it. It is asked after the response was sent.

| What happens | What the Microgateway does |
|---|---|
| No answer within 3 seconds | It gives up on this block |
| 5 failures in a row | It asks nothing for 30 seconds, then tries again |
| More content than it can ask about | It drops the question if it waited for 2 seconds or 1,000 others wait |
| The provider's budget is spent | It asks nothing |

In all these cases a block stays in the category its rule chose. If no rule placed it, it is listed as *Unclassified (not attempted)*. It is not asked about later, but the same content in another call can be.

**Each Microgateway asks 4 questions at a time.** That is about 20 to 30 blocks per second if the model answers in 0.15 to 0.2 seconds. If you have more, lower the sample or add Microgateways.

## Watch it

**Settings → Context ledger** shows, for the last 7 days, the calls, their estimated cost, and how many blocks stayed unclassified because the model was busy, not available or sampling, or because its privacy score is too low.

Blocks that stayed in a rule's category are not in these numbers. The Microgateways count them in `aistudio_ledger_classifier_blocks_total`:

| `outcome` | Meaning |
|---|---|
| `classified` | The model answered |
| `reused` | The Microgateway knew the answer, or was asking about the same content already |
| `unusable` | The model refused, or its answer was not one of the categories |
| `privacy` | Not sent, because the classifier's privacy score is too low |
| `sampled_out` | Not in the sample |
| `dropped` | Too much waited, or the Microgateway was stopping |
| `timeout`, `error` | The call failed |
| `paused` | Not asked during the 30 seconds after 5 failures |
| `budget` | The provider's budget is spent |
| `no_text` | Nothing in the block may be sent, such as a tool result with only an image |

### An added category stays empty

Check in this order:

1. The version with the category is chosen under **Taxonomy version**. Publishing alone is not enough.
2. A classifier model is chosen. If the page says that the provider **cannot be used now**, it is inactive, has a namespace, or its default model is not a decision model.
3. You pushed the configuration afterwards, and there was new traffic.
4. The category is not below one whose content is [never sent](#limits).
5. The category is part of the one its content is in today.
6. The metric above shows no large number of `privacy`, `dropped`, `budget` or `error`.

## API

For full administrators. In the Community Edition these answer `402`.

| Request | Use |
|---|---|
| `GET /api/v1/taxonomies` | List the taxonomies with their versions |
| `POST /api/v1/taxonomies` | Fork a published version |
| `PUT /api/v1/taxonomies/{id}` | Change the name and description |
| `GET /api/v1/taxonomies/{id}/versions/{version}` | Read a version with its categories |
| `POST`, `PUT`, `DELETE /api/v1/taxonomies/{id}/draft` | Start, save or discard the draft |
| `POST /api/v1/taxonomies/{id}/publish` | Publish the draft |
| `GET /api/v1/ledger-classifier` | Possible classifiers with their estimates, and what the chosen one did in the last 7 days |
| `PUT /api/v1/ledger-settings` | Choose the version and the classifier |

To save, publish or discard a draft, send the `updated_at` you read with it, for `DELETE` as a query parameter. If someone changed the draft since, the answer is `409`: read it again.

In `PUT /ledger-settings`, `enabled` and `retention_days` are required. What else you leave out stays as it is. `taxonomy_version_id: 0` is AI Studio's own taxonomy, `classifier_llm_id: 0` no classifier, and `classifier_sample` a share from above 0 to 1:

```json
{
  "enabled": true,
  "retention_days": 7,
  "taxonomy_version_id": 4,
  "classifier_llm_id": 12,
  "classifier_sample": 0.1
}
```

## See also

- [Context Ledger](./context-ledger.md): what is recorded, disk space and exactness
- [Decision Models](./decision-models.md): providers, prices and analytics
- [Coding Agents](./coding-agents.md): recognised agents and coding sessions
- [Observability](./observability.md): all metrics
