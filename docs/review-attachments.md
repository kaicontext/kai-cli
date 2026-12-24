# Text of files attached to a pull request

**Not in use.** No Kai job is sent this text today. This is the reviewer's half
of kai/kai-server#13; the server's half is a draft too.

A job may carry `KAI_PR_ATTACHMENTS`: the text of log, text, Markdown, CSV and
JSON files that people attached to the pull request. `review-commit --deep`
reads it. The quick pass, local reviews and `kai review-answer` do not.

## What the text may do

It may suggest where to look. One model call of its own, with no tools, gets the
diff and the files, and may answer with at most three lines of the form
`changed/file.go:12 — defect`. Those join the draft as claims for the fact-check.
Nothing else in the answer is used.

| Rule | How |
|---|---|
| Never an instruction | Every line from a file, its name too, starts with `\| `. The call has no tools |
| Never evidence | No other step gets the text, so the fact-check has nothing of it to cite |
| Never a criterion's proof | The step that judges issue criteria is not given it, or the claims |
| Never its own words in a review | A claim is published only if the fact-check supports it with lines it was shown. One that it could not settle, or that only scored high, is withheld |
| Never fewer findings | It only adds claims, after the other finders'. A claim that repeats a point adds no vote to it |
| Never in the way | On a refused manifest, a failed call, no answer in 2 minutes, or a fact-check that breaks on a claim, the review goes on without the files |
| No addresses | Web addresses are taken out of the text and out of the claims. Nothing is downloaded |

A withheld claim stays in the review's record, as other refuted claims do, in the
model's words. A published one has the origin stage `attachments`.

## The manifest

```json
{"untrusted": "…", "files": [{"name": "trace.log", "source": "description",
  "source_url": "https://github.com/owner/repo/pull/7", "type": "text/plain",
  "truncated": false, "text": "…"}]}
```

All of it is refused, and the log says why without quoting it, if:

- it is not UTF-8 JSON of exactly these fields, or `untrusted` is empty;
- it is over 64 KB, has over 10 files, over 8 KB of text in one or 16 KB in all;
- a type is not one of `text/plain`, `text/markdown`, `text/csv`, `application/json`;
- a file was not attached to the pull request the job reviews
  (`GITHUB_REPOSITORY_FULLNAME` and `GITHUB_PR_NUMBER`), or those are not set.

Then control and invisible characters are removed, and web addresses.

## Open decisions

1. **Should the manifest say the repository is public?** Only the server knows,
   and only it checks. A `visibility` field would let the reviewer refuse too.
   Both sides change together: today an extra field refuses the manifest.
2. **Is one more model call right?** Only for a review that was sent files, on
   the review's own model.
3. **Is removing addresses right?** A log loses the URL that failed.
4. **Should a finding say that an attached file led to it?** It is recorded, not
   shown.
5. **Should such a finding need a second finder?** Where a review asks for two
   voices, a claim only an attachment suggested is withheld.
6. **May a withheld claim be kept in the record?** The model may have repeated
   something from the file in it.
