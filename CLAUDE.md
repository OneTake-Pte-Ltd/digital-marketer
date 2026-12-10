# Neil — Architecture Reference

This file is the primary reference for AI-assisted maintenance of the Neil Mattermost plugin. Read it before modifying any server-side code.

## Overview

Neil is a Mattermost plugin (Go, server-only logic with a minimal webapp for settings). It has three subsystems:

1. **Telegram Listener** — receives channel posts via webhook and stores them in the Mattermost KV store.
2. **Morning Processor** — runs at 06:00 CET, reads yesterday's posts, transcribes media, runs the email pipeline, and posts results to Mattermost.
3. **Mattermost Interface** — slash command, mention trigger, and bot user for posting.

There is no external database. All state lives in the Mattermost plugin KV store.

## File Map

```
server/
  main.go                   Entry point. Imports _ "time/tzdata" for embedded CET timezone data.
  plugin.go                 Plugin struct, OnActivate, OnDeactivate, ExecuteCommand,
                            MessageHasBeenPosted, ServeHTTP, postToChannel, registerWebhook,
                            createPost (thread replies, attachments), postText (always attaches
                            the text; shows it inline too when it fits in maxPostRunes = 16383,
                            Mattermost's message limit).
  api.go                    HTTP router. /telegram/webhook (no auth), /api/v1/* (auth-protected).
                            acceptsChannel drops posts from channels other than
                            TelegramChannelUsername.
  api_test.go               Webhook channel filter.
  configuration.go          Plugin settings struct, getConfiguration/setConfiguration,
                            OnConfigurationChange (re-registers Telegram webhook on save).
  job.go                    Hourly cluster job; fires processor at 06:00 CET, skips if already run.
  processor.go              RunProcessor: Steps 2.1–2.7 orchestration. Also contains CET helpers,
                            loadAssets, transcribeMediaPost, uploadMedia, buildDayContext,
                            postEmailResult, handleProcessorError, stopRun, extensionForFile.
                            Each run has a 45-minute context (processorTimeout), recovers
                            from panics, and holds its date in Plugin.runningDates.
  progress.go               runProgress: one Mattermost post per run, edited at each step;
                            mirrors the step into RunStatus.Step. result() replies in that
                            post's thread with each transcription, the output of steps A-D and
                            each language version (steps E and F). RunStatusReport and
                            formatRunStatus back /neil status.
  types.go                  All shared structs: TelegramPost, MediaRecord, RunStatus, DayContext,
                            PipelineInput, PipelineResult, raw Telegram API types.
  skills.go                 Eight Go string constants, one per prompt skill (email principles,
                            CTA, nurture, copy review, humanize copy, language version, fluency
                            check, storyselling framework).
  url_run.go                RunProcessorURL: `/neil run <https link>` transcribes one file through
                            ElevenLabs (no Telegram, no Bunny) and writes the email from it alone.
                            directDownloadURL (Dropbox, Google Drive share links), urlRunLabel.
  revise.go                 Feedback revisions: a reply in a final email's thread (configured
                            channel, not Neil) runs stepRevise on each language at once from the
                            stored versions + the reply (text attachments included), then posts
                            the revised email in the thread and stores it as the new base.
  revise_test.go            reviseAll, ReviseEmail end to end, thread detection, URL helpers.
  telegram.go               telegramClient: SetWebhook, DeleteWebhook, GetFileURL,
                            parseUpdate (converts raw Telegram update to TelegramPost).
  bunnycdn.go               bunnyCDNClient: FetchFile; POSTs the Telegram file URL to the Bunny
                            Edge Script, which downloads it into storage and returns
                            JSON {"url": "..."}. Retries network errors and 5xx
                            (3 attempts); summarizeErrorBody shortens HTML error pages.
  elevenlabs.go             elevenLabsClient: Transcribe — multipart POST to ElevenLabs Scribe v2
                            using the public CDN URL.
  anthropic_pipeline.go     anthropicClient (Send with 3-retry backoff), RunPipeline (A–F),
                            stepA-stepD, buildContextSummary, findPlaceholders,
                            extractTagged, finalVerdict.
  languages.go              emailLanguages (fr, es, pt, it, ja, English else branch);
                            translateAll runs stepE and stepF per language, all at once;
                            assembleEmail builds the Liquid switches and places the signature;
                            parseLanguageVersion, singleLine.
  languages_test.go         Per-language steps E/F, assembly, a failed language, RunPipeline.
  plugin_test.go            Smoke test: router initializes without panic.
  processor_test.go         RunProcessor against a fake KV store and mock API: progress post,
                            panic recovery, one run per date.
  anthropic_pipeline_test.go  Steps C/E/F against a fake Anthropic server; Liquid parsing.
  media_test.go             Bunny retries, token redaction, caption URLs, buildDayContext.

  command/
    command.go              /neil run|status [YYYY-MM-DD], /neil run <https link> slash command.
                            Rejects malformed dates and non-https links. Accepts Runner interface
                            (implemented by Plugin: RunProcessor, RunProcessorURL, RunStatusReport).
    command_test.go         Unit tests for command parsing.
    mocks/mock_commands.go  MockCommand for use in plugin-level tests.

  store/kvstore/
    kvstore.go              KVStore interface (12 methods).
    neil.go                 Client implementation using pluginapi KV. Key format functions.

assets/
  brand-profile.md          Sender identity, voice/tone rules, UTM defaults. Read at runtime.
  audience-segment.md       Segment definition: opt-in origin, awareness level, pain, 3AM question.
  avatar.md                 Laurent avatar — detailed psychographic profile.

edge-scripts/
  neil-upload.js            Bunny Edge Script. Validates Authorization header. POST /fetch/{path}
                            downloads a source_url (api.telegram.org only) into the BunnyCDN
                            Storage Zone; PUT /upload/{path} (legacy) stores raw bytes.
                            Both return {"url": "..."}. Deployed to Bunny script 87710 by
                            .github/workflows/deploy-bunny-edge-script.yml.
```

## KV Store Key Schema

| Key | Value | Written by | Read by |
|---|---|---|---|
| `tg:post:{YYYY-MM-DD}:{message_id}` | `TelegramPost` JSON | Webhook handler | RunProcessor |
| `tg:index:{YYYY-MM-DD}` | `[]int64` (ordered message IDs) | Webhook handler | RunProcessor |
| `run:status:{YYYY-MM-DD}` | `RunStatus` JSON (status, last step, error) | RunProcessor, runProgress | runJob (duplicate guard), /neil status |
| `media:{message_id}` | `MediaRecord` JSON (CDN URL + transcription) | transcribeMediaPost | transcribeMediaPost (reuses stored work on replay) |
| `email:{post_id}` | `EmailRecord` JSON (label, language versions, revision count) | writeEmail, ReviseEmail | MessageHasBeenPosted (is this reply in an email thread?), ReviseEmail |
| `neil:webhook:secret` | string (hex-encoded 32 bytes) | registerWebhook (once) | handleTelegramWebhook |

The index key uses a 5-attempt optimistic CAS loop (get-modify-set) in `AppendToIndex` to handle concurrent webhook deliveries safely.

## Configuration Fields

All fields map 1:1 to `plugin.json` settings. Access via `p.getConfiguration()` anywhere in the server package.

| Field | Type | Default | Notes |
|---|---|---|---|
| `BotDisplayName` | string | `"Neil"` | Bot user display name on Mattermost |
| `ChannelID` | string | | Required; channel where Neil posts results |
| `UsersToTag` | string | | Comma-separated usernames; @-mentioned in each post |
| `TelegramChannelUsername` | string | | Only posts from this channel are stored (case and a leading `@` ignored); empty accepts every channel with a warning |
| `TelegramBotToken` | string | | Required; triggers webhook registration on change |
| `BunnyCDNEdgeScriptURL` | string | | Base URL for the Bunny Edge Script proxy |
| `BunnyCDNEdgeScriptSecret` | string | | Sent as the `Authorization` header to the Edge Script |
| `ElevenLabsAPIKey` | string | | Used by `elevenLabsClient` |
| `AnthropicAPIKey` | string | | Used by `anthropicClient` |
| `AnthropicModel` | string | `"claude-sonnet-5-5"` | Passed to every Anthropic API call; the default applies only when the setting is empty |
| `DefaultCTAURL` | string | | Fallback CTA when no link is found in Telegram posts |
| `OfferDescription` | string | | Injected into Step B as the Bridge offer description |
| `TranscriptionLanguage` | string | `"fr"` | BCP-47 code passed to ElevenLabs |

## Email Pipeline (Steps A–F)

All steps are in `server/anthropic_pipeline.go`. Each step calls `anthropicClient.Send(ctx, system, user)` with exponential backoff (3 attempts, 2s/4s delays). A `permanentError` (a 4xx other than 429, or an answer cut off at `maxTokens` = 16000) is not retried, and retries stop when the run's context ends. Steps C and F treat a cut-off answer like an unusable one and keep their current version; in the other steps it fails the run. Requests are non-streaming with a 10-minute HTTP timeout. Every request sends the system prompt as one block with `cache_control` (5-minute cache), so the language steps E and F and revisions, which share one system prompt per step, read it from the cache. Thinking stays at the model's default (adaptive on Claude 5 models) with `output_config.effort` = `medium`, so it leaves room for the answer within `maxTokens`. For models that accept it (`supportsServerFallback`: Sonnet 5.5, Opus 5, Fable and Mythos 5), the request adds `fallbacks: "default"` with the `server-side-fallback-2026-07-01` beta header: a refused request is answered by the fallback model in the same call. The answer is the concatenation of the response's `text` blocks: models that think by default (the Claude 5 family) return empty `thinking` blocks first. An answer with no text is an error; a `refusal` stop reason is a `permanentError`. `RunPipeline` reports to a `pipelineReporter`: `step` as each step starts, `result` with the output of steps A to D and each language version.

| Step | Function | Input | Output | Retries |
|---|---|---|---|---|
| A | `stepA` | DayContext, CTALinksFound, DefaultCTAURL | CTA brief (URL, text, placement) | None |
| B | `stepB` | CTA brief, OfferDescription, DayContext summary, brand/audience/avatar/nurture/storyselling | Storyselling email draft (FR) | None |
| C | `stepC` | Email draft, CTA brief, source content (transcriptions) | Light edit: edited draft from `<revised_email>` and the list of changes from `<changes>`; only sentences breaking a check of `skillEmailCopyReview` change | One pass; keeps the step B draft with a warning when the answer has no usable email |
| D | `stepD` | Reviewed draft | Humanized draft from `<humanized_email>` (AI artefacts removed) | None |
| E | `stepE` (per language) | Humanized French draft, CTA brief, one language | That language's version from `<title>`, `<preheader>`, `<body>`, `<ps>` (no Liquid tags, no signature) | 2 attempts |
| F | `stepF` (per language, not French) | One language version, French original for meaning | Corrected version from `<final_version>`; loops up to 2× until `VERDICT: READY FOR PRODUCTION` | Up to 2 iterations; never fails |

Every step's input is wrapped in XML-style tags and every output is read back from tags with `extractTagged`. Only the extracted content moves to the next step or loop iteration; review notes and verdicts never do. `finalVerdict` reads the text after the last `VERDICT:`.

Steps E and F run once per language in `languages.go`, all six languages at the same time (`translateAll`), so no request has to hold the whole six-language email. Step F keeps the last usable version: a fluency pass that can't be read, or fails, is discarded with a warning. If French or English fails at step E, the run fails; any other failed language is left out of the switch, so its readers get the English version, and a warning is posted.

`assembleEmail` builds the Liquid in code: the title and pre-header are one-line case switches (UserList's fields are one line; `singleLine` joins any line breaks), the body a multi-line switch. Without a P.S., `{{snippets.en_signature_sebastien}}` goes once after `{% endcase %}`; with one, it goes before the P.S. inside each language. Blank lines are removed from bodies.

`postEmailResult` posts the final email (through `postEmail`, also used for revisions) and `writeEmail` stores its language versions under the post ID; when it exceeds Mattermost's 16,383-character limit, the message body is attached as a file. A failed post fails the run instead of being reported as done.

`RunPipeline` adds a warning when `findPlaceholders` finds bracketed text that isn't a Markdown link in the final email. The writing rules live in the prompts: no placeholders, active voice and full sentences are in step B's instructions, step C's light edit checklist and the humanize skill (categories 7 and 8). There is no length limit: the story takes the space it needs.

## Telegram Webhook Flow

1. Neil generates a 32-byte random secret on first activation and stores it under `neil:webhook:secret`.
2. `registerWebhook` calls Telegram's `setWebhook` with the URL `{SiteURL}/plugins/com.onetake.neil/telegram/webhook` and the secret.
3. Telegram sends each channel post as a POST to that URL with the `X-Telegram-Bot-Api-Secret-Token` header.
4. `handleTelegramWebhook` (in `api.go`) validates the header, drops posts whose `chat.username` isn't the **Telegram Channel Username** setting (`acceptsChannel`; answered 200 so Telegram doesn't resend them), calls `parseUpdate`, and stores the post + appends to the day index.
5. `registerWebhook` is called again on every `OnConfigurationChange` so a token or URL change automatically re-registers.

The webhook route is registered outside the `MattermostAuthorizationRequired` middleware; Telegram sends unauthenticated requests.

## Media Upload and Transcription

Only posts with `MessageType` of `voice`, `audio`, `video`, or `video_note` are processed; `text`, `photo` and `document` posts are ignored, links included. `audio` is an audio file (mp3, m4a...) posted as music; a file sent "as a file" (Telegram `document`) becomes `audio` or `video` from its MIME type, else `document`. Telegram bots can only download files up to 20 MB. For each one, `transcribeMediaPost`:

1. Reads the `MediaRecord`. If it already holds a transcription (from an earlier run of the same date), that transcription is reused.
2. If there is no CDN URL yet, `uploadMedia` resolves the Telegram download URL with `GetFileURL` and passes it to the Edge Script (`FetchFile`). The Edge Script downloads the file from Telegram and writes it to BunnyCDN storage, so the file never passes through the Mattermost server. The returned CDN URL is stored. The file extension comes from the Telegram file path (`extensionForFile`).
3. Sends the CDN URL to ElevenLabs and stores the transcription in the same record. An empty transcription counts as a failure.

A post that fails at any step gets one warning in Mattermost and is left out of the email. `buildDayContext` uses only the successfully transcribed posts, and CTA links come only from their captions. If no post was transcribed, the run stops with status `failed_no_transcription`.

The CDN URL is public. ElevenLabs fetches the file directly from the CDN.

The Telegram file URL embeds the bot token; the Edge Script never echoes it in its error responses. Telegram error messages are passed through `telegramClient.redact` because Go's HTTP errors include the request URL, which embeds the bot token. Telegram entity offsets are UTF-16 code units; `bareURLs` slices accordingly.

## CET Timezone

`cetLocation` is initialized in `processor.go`'s `init()` using `time.LoadLocation("Europe/Paris")`. If the timezone database is absent, it falls back to `time.FixedZone("CET", 3600)` (UTC+1, non-DST). The `_ "time/tzdata"` import in `main.go` embeds the full IANA timezone database into the binary to prevent this fallback under normal conditions.

## Asset Loading

`loadAssets` reads `brand-profile.md`, `audience-segment.md`, and `avatar.md` from `{GetBundlePath()}/assets/` at processor run time. If any file is missing, the pipeline runs with empty strings for those inputs and logs a warning.

## Extending the Pipeline

To add a new pipeline step:
1. Add a `stepG` function in `anthropic_pipeline.go` following the same signature pattern.
2. Call it from `RunPipeline` in the correct sequence.
3. Add the relevant skill content as a constant in `skills.go` if the step needs a new system prompt section.

To change the email language set:
- Update `emailLanguages` in `languages.go` (code and name; an empty code is the English else branch).
- Update the tone, time and currency lists in the `skillEmailLanguageVersion` constant in `skills.go`.
- Update the `skillEmailFluencyCheck` constant if the new language needs specific fluency notes.

To change the morning run time:
- The job fires every hour via `cluster.MakeWaitForRoundedInterval(1*time.Hour)`.
- The guard in `runJob` checks `currentHourInCET() != 6`. Change `6` to any 0–23 value.

## Common Maintenance Tasks

**Update the offer description without redeploying:** Change the **Offer Description** setting in System Console. It is injected into Step B at run time.

**Replay a past date:** Run `/neil run 2025-01-15`. The command rejects anything that isn't `YYYY-MM-DD`; no date means yesterday. A replay only rereads what the webhook stored: a bot cannot reread old channel posts, so a post stored without its file can't be recovered this way.

**Write an email from a missed audio:** Run `/neil run <https link to the file>`. The run (`RunProcessorURL`, through `runWith` like date runs) is named `{today}-{file name}`; its status key uses that name, which `/neil status` doesn't accept.

**Revise an email:** reply in its thread. `stepRevise` gets only that language's latest version, the French version for reference and the feedback; a language that fails keeps its version with a warning. One revision per thread at a time (`Plugin.revising`).

**Find out why a run went quiet:** Run `/neil status 2025-01-15`. A status of `started` with no run active in this process is reported as interrupted (the plugin restarted mid-run).

**Rotate the BunnyCDN secret:** Update `UPLOAD_SECRET` in the Bunny Edge Script dashboard and the **BunnyCDN Edge Script Secret** setting in Mattermost. Changes take effect immediately on the next processor run.

**Rotate the Telegram webhook secret:** Delete the KV key `neil:webhook:secret` via the Mattermost KV store API or a custom admin endpoint. On the next plugin reload, `registerWebhook` generates a new secret and re-registers.
