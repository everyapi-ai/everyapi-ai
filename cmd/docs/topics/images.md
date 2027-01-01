# Generating images

`everyapi image` turns a prompt into image files on disk, through the same relay key every other API call uses. It covers the regular image models with one command, and Midjourney, which works in rounds, with `everyapi image mj`.

## Before you start

You need to be logged in (`everyapi auth login`) and to own an enabled API key. Generation is billed to that key like any other relay call, per image or per Midjourney job, at the rates `everyapi models pricing` shows. See which image models your key can reach:

```
everyapi image models
```

The model marked `*` is the one used when you do not pass `-m`. If the list is empty, your key's routing group carries no image model: pick another key with `everyapi token switch`, or pass `--group <name>`.

## Regular image models

```
everyapi image a red fox in fresh snow, watercolor
everyapi image "a ceramic mug" -m gpt-image-2 -o ./out
everyapi image "app icon, flat, white background" -n 4
everyapi image "mountain sunrise" --size 1536x1024 --quality high
echo "a lighthouse at dusk" | everyapi image
everyapi image "a poster" --json
everyapi image "put snowy mountains behind her" -i photo.png
```

The prompt is everything that is not a flag, so quotes are optional and flags can go before, after or between its words. Put the prompt after `--` when it starts with a dash. A prompt piped in on stdin keeps long or multi-line text out of shell quoting; at a terminal with no prompt, the command asks for one.

- `-m`, `--model`: image model id. Default: the `*` entry of `everyapi image models`.
- `-n`: number of images, 1 to 10. Default 1.
- `-i`, `--image`: a reference image file; repeat it for several. See "Working from reference images" below.
- `--size`: `WxH`, such as `1024x1024` or `1536x1024`. Model default when omitted.
- `--quality`: such as `low`, `medium` or `high`. Model default when omitted.
- `--watermark`: `true` or `false`, for models that label their output, such as Seedream. Model default when omitted; a model that does not know the option may ignore or reject it.
- `-o`, `--out`: directory to save into. Default: the current directory.
- `--group`: use the key assigned to this routing group.
- `--json`: print the saved paths (and any per-image errors) as JSON.

With `--json` the command prints one document once every image is saved. `url` is present when the provider answered with a link rather than inline data, `revised_prompt` when the model rewrote the prompt, and `errors` only when some images failed:

```
{
  "model": "gpt-image-2",
  "images": [
    {
      "path": "out/everyapi-20261212-075834-1.png",
      "revised_prompt": "A ceramic mug on a wooden table..."
    }
  ],
  "errors": [
    "#2: 503: upstream busy"
  ]
}
```

Each image is saved as `everyapi-<date>-<time>-<n>.<ext>`, with the extension taken from the image itself (png, jpg, webp). An existing file is never overwritten; a numeric suffix is added instead.

`-n` is sent as that many single-image requests, at most four at a time, because providers disagree on asking for several in one request: some ignore it and return one image, some reject it. If one of the requests fails, the images that succeeded are still saved and the failure is printed next to them; the command only fails when nothing could be saved.

`--size` and `--quality` are passed to the model as asked. Not every model honours every value: a model may round to the nearest size it supports or ignore the quality hint. Check the saved file rather than assuming the requested dimensions.

### Working from reference images

```
everyapi image "put snowy mountains behind her, keep the person" -i photo.png
everyapi image "she wears the coat in image 2" -i person.png -i coat.png
```

With `-i` the request goes to `/v1/images/edits` and carries the images together with the prompt. Several images are sent in the order given, and some models treat the first one as the base picture. A file that is missing, is not an image or is larger than 20 MB stops the command before anything is sent, so nothing is billed. Whether references are supported, and how many, depends on the model.

## Midjourney

Midjourney does not answer with a finished image. You submit a job, it renders for a while, and the result is a 2x2 grid of four candidates that you then act on: upscale one, make variations of one, reroll, and so on. Each of those is a new job with its own result. `everyapi image mj` submits a job, waits for it, saves the image, and lists what you can do next.

### Start with a prompt

```
everyapi image mj a lighthouse on a cliff at dusk, oil painting
```

```
Submitted Midjourney task 1581085991028558262, waiting for the image…
Progress 0%
Saved everyapi-mj-1581085991028558262.webp
Task 1581085991028558262
Actions: u1 u2 u3 u4 reroll v1 v2 v3 v4
Next: everyapi image mj action 1581085991028558262 u1
```

The saved file is the grid. Keep the task id: every next step refers to it. The four images are numbered left to right, then top to bottom, and `u` and `v` take that number:

```
+-------+-------+
|   1   |   2   |
+-------+-------+
|   3   |   4   |
+-------+-------+
```

 Midjourney's own parameters go at the end of the prompt as usual, such as `--ar 16:9`, `--v 6.1` or `--stylize 250`.

### Act on a result

```
everyapi image mj action <task-id> <action>
```

On a grid:

- `u1` to `u4`: upscale one image of the grid into a single image. Billed as `mj_upscale`.
- `v1` to `v4`: four new variations of one image of the grid. Billed as `mj_variation`.
- `reroll`: run the same prompt again for a fresh grid. Billed as `mj_reroll`.

On an upscaled image:

- `vary-strong`: four variations that move far from it. Billed as `mj_high_variation`.
- `vary-subtle`: four variations that stay close to it. Billed as `mj_low_variation`.
- `zoom-2x`, `zoom-1.5x`: pull the camera back and paint the surroundings. Billed as `mj_zoom`.
- `pan-left`, `pan-right`, `pan-up`, `pan-down`: extend the picture in one direction. Billed as `mj_pan`.
- `upscale-subtle`, `upscale-creative`, `upscale-4x`: upscale it again. Billed as `mj_upscale`.

Only the actions the job actually offers work, and they depend on the job and the Midjourney version. Each finished job prints its own list, and an action it does not offer is refused with the ones it does. In particular, an upscale made with the current default version offers `upscale-4x`, `vary-subtle` and `vary-strong` but no zoom or pan; add `--v 6.1` to the original prompt when you need those. Buttons that open a dialog in Discord (Vary Region, Custom Zoom) and Animate are not available.

### A full round

```
everyapi image mj a lighthouse on a cliff at dusk --v 6.1
everyapi image mj action <grid-task> u2
everyapi image mj action <upscale-task> zoom-2x
everyapi image mj action <zoom-task> v3
```

The first command makes the grid, the second upscales its second image, the third zooms out from that upscale, and the fourth makes variations of the third image of the zoomed grid. Every step saves its own file, named after its task id.

### What a round costs

Every job is billed once, when it is submitted: the `/imagine` that makes the grid, and then each action, at the price of the `mj_*` model named above. Nothing is charged for waiting, for `wait`, or for downloading the image. The full round above is four jobs: one `mj_imagine`, one `mj_upscale`, one `mj_zoom` and one `mj_variation`. `everyapi models pricing` lists the current price of each. A job that Midjourney refuses or that fails is refunded.

### When a job takes long

A job usually finishes in under a minute, longer when the Midjourney queue is busy. The command waits up to ten minutes. If that runs out, the job keeps running on Midjourney's side; collect it later without paying again:

```
everyapi image mj wait <task-id>
```

### Options

`-o`/`--out`, `--group` and `--json` work as for regular models. With `--json` the command prints the task id, the action that produced it, the saved path, the image URL and the available actions, which is the easiest way to chain steps in a script:

```
everyapi image mj "a red fox" --json | jq -r .task_id
```

```
{
  "task_id": "1581085991028558262",
  "action": "IMAGINE",
  "path": "everyapi-mj-1581085991028558262.webp",
  "image_url": "https://app.everyapi.ai/mj/image/1581085991028558262?sig=...",
  "actions": ["u1", "u2", "u3", "u4", "reroll", "v1", "v2", "v3", "v4"]
}
```

A prompt that itself starts with `action` or `wait` goes after `--`: `everyapi image mj -- action figure on a shelf`.

### Continuing in the dashboard

Jobs started from the CLI are ordinary Midjourney jobs on your account. They appear in the image history of the dashboard's Create page (https://app.everyapi.ai/create), where the same actions are buttons. A job started there can be continued here with its task id, and the other way round.

## What is not supported

- Midjourney Blend, Describe and Shorten, and the buttons that open a dialog in Discord: Vary (Region) and Custom Zoom.
- Midjourney Animate and video, and image models whose only API is video.
- Midjourney models in `everyapi image -m`: they only run through `everyapi image mj`.

## When something fails

- `no usable relay API key`: create an API key in the dashboard, then run `everyapi auth login` again.
- `the relay API key was rejected`: the key is disabled, expired or out of quota. Top up, or switch keys with `everyapi token switch`.
- An error saying no channel is available for the model: your key's group does not carry it. `everyapi image models` lists what it does carry.
- A Midjourney job that ends in `failed: ...` was refused by Midjourney, most often for a prompt it does not allow. The reason is printed as Midjourney gave it.
