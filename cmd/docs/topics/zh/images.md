# 生成图片

`everyapi image` 把提示词变成保存在本地的图片文件，走的是和其他 API 调用相同的中转 key。普通图片模型用一条命令搞定；Midjourney 要一轮一轮地操作，用 `everyapi image mj`。

## 开始之前

需要先登录（`everyapi auth login`），并且账号上有一个启用的 API key。生图和其他中转调用一样计到这个 key 上：普通模型按张，Midjourney 按任务，价格见 `everyapi models pricing`。先看看你的 key 能用哪些图片模型：

```
everyapi image models
```

带 `*` 的是不加 `-m` 时默认使用的模型。列表为空说明这个 key 所在的路由分组没有图片模型：用 `everyapi token switch` 换一个 key，或者加 `--group <分组>`。

## 普通图片模型

```
everyapi image 雪地里的红狐狸，水彩风格
everyapi image "陶瓷马克杯" -m gpt-image-2 -o ./out
everyapi image "应用图标，扁平，白色背景" -n 4
everyapi image "山间日出" --size 1536x1024 --quality high
echo "黄昏的灯塔" | everyapi image
everyapi image "一张海报" --json
everyapi image "把背景换成雪山" -i photo.png
```

除参数以外的内容都是提示词，所以引号可加可不加，参数放在提示词前面、后面或中间都行。提示词以 `-` 开头时，放在 `--` 之后。长提示词或多行提示词可以从管道传入，不用操心 shell 的引号；在终端里不给提示词时，命令会提示你输入。

- `-m`、`--model`：图片模型 id。默认是 `everyapi image models` 里带 `*` 的那个。
- `-n`：生成张数，1 到 10，默认 1。
- `-i`、`--image`：参考图文件，可重复传多张。见下文「用参考图」。
- `--size`：`宽x高`，比如 `1024x1024`、`1536x1024`。不填用模型默认值。
- `--quality`：比如 `low`、`medium`、`high`。不填用模型默认值。
- `--watermark`：`true` 或 `false`，用于会在图片上加标识的模型（比如 Seedream）。不填用模型默认值，不认识这个参数的模型可能忽略或拒绝它。
- `-o`、`--out`：保存目录，默认当前目录。
- `--group`：使用分配到这个路由分组的 key。
- `--json`：以 JSON 输出保存路径（以及个别图片的失败原因）。

加 `--json` 时，所有图片保存完后输出一份 JSON。模型返回的是链接而不是内嵌数据时有 `url`；模型改写了提示词时有 `revised_prompt`；只有部分图片失败时才有 `errors`：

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

每张图保存为 `everyapi-<日期>-<时间>-<序号>.<扩展名>`，扩展名按图片实际格式定（png、jpg、webp）。同名文件不会被覆盖，而是在文件名后加数字。

`-n` 实际是拆成同样数量的单张请求发出，最多同时 4 个。原因是各家对"一次要多张"的处理不一致：有的忽略、只给一张，有的直接拒绝。其中某个请求失败时，成功的图照样保存，失败原因打印在旁边；只有一张都没保存成功时命令才算失败。

`--size` 和 `--quality` 会原样传给模型，但不是每个模型都照办：有的会取最接近的支持尺寸，有的会忽略质量参数。以保存下来的文件为准，不要假定一定是你要的尺寸。

### 用参考图

```
everyapi image "把背景换成雪山，人物不变" -i photo.png
everyapi image "图一人物穿图二的外套" -i person.png -i coat.png
```

加上 `-i` 后，请求改走 `/v1/images/edits`，图片和提示词一起发出。多张图按传入的顺序发送，有的模型把第一张当作底图。文件不存在、不是图片或超过 20 MB 时，命令直接报错，不会发出请求，也不计费。是否支持参考图、最多几张，由模型决定。

## Midjourney

Midjourney 不会直接给出成品图。你提交一个任务，它渲染一段时间，结果是 2x2 的四宫格，然后你在上面继续操作：放大其中一张、基于某一张出变体、重新生成等等。每一步都是一个新任务，有自己的结果。`everyapi image mj` 负责提交任务、等它完成、保存图片，并列出下一步能做什么。

### 第一步：用提示词出四宫格

```
everyapi image mj 悬崖上的灯塔，黄昏，油画
```

```
已提交 Midjourney 任务 1581085991028558262，等待出图……
进度 0%
已保存 everyapi-mj-1581085991028558262.webp
任务 1581085991028558262
可继续：u1 u2 u3 u4 reroll v1 v2 v3 v4
下一步：everyapi image mj action 1581085991028558262 u1
```

保存下来的就是四宫格。记下任务 ID，之后每一步都要用到它。四张图的编号是从左到右、再从上到下，`u` 和 `v` 后面的数字就是这个编号：

```
+-------+-------+
|   1   |   2   |
+-------+-------+
|   3   |   4   |
+-------+-------+
```

Midjourney 自己的参数照常写在提示词末尾，比如 `--ar 16:9`、`--v 6.1`、`--stylize 250`。

### 第二步：在结果上继续操作

```
everyapi image mj action <任务ID> <操作>
```

四宫格上可用：

- `u1` 到 `u4`：把四宫格里的某一张放大成单张图。按 `mj_upscale` 计费。
- `v1` 到 `v4`：基于某一张生成四张新变体。按 `mj_variation` 计费。
- `reroll`：用同样的提示词重新出一组四宫格。按 `mj_reroll` 计费。

放大后的单张图上可用：

- `vary-strong`：生成四张差异较大的变体。按 `mj_high_variation` 计费。
- `vary-subtle`：生成四张差异较小的变体。按 `mj_low_variation` 计费。
- `zoom-2x`、`zoom-1.5x`：镜头拉远，补画周围的画面。按 `mj_zoom` 计费。
- `pan-left`、`pan-right`、`pan-up`、`pan-down`：把画面往一个方向延伸。按 `mj_pan` 计费。
- `upscale-subtle`、`upscale-creative`、`upscale-4x`：再放大一次。按 `mj_upscale` 计费。

只有任务实际提供的操作才能用，具体有哪些取决于任务本身和 Midjourney 版本。每个任务完成时都会列出自己可用的操作；用了它没有的操作，命令会拒绝并列出可用的。特别注意：用当前默认版本（V9）放大后的图只有 `upscale-4x`、`vary-subtle` 和 `vary-strong`，没有 zoom 和 pan；需要这两个时，在最初的提示词末尾加 `--v 6.1`。Discord 里会弹出对话框的按钮（Vary (Region)、Custom Zoom）和 Animate 不支持。

### 完整的一轮

```
everyapi image mj 悬崖上的灯塔，黄昏 --v 6.1
everyapi image mj action <四宫格任务ID> u2
everyapi image mj action <放大任务ID> zoom-2x
everyapi image mj action <拉远任务ID> v3
```

第一条出四宫格，第二条放大其中第 2 张，第三条从放大图拉远镜头，第四条基于拉远后四宫格里的第 3 张出变体。每一步都会保存自己的文件，文件名里带着任务 ID。

### 一轮要花多少钱

每个任务在提交时计费一次：出四宫格的 `/imagine` 一次，之后每个操作各一次，按上面标注的 `mj_*` 模型价格计。等待、`wait` 和下载图片都不收费。上面完整的一轮是 4 个任务：`mj_imagine`、`mj_upscale`、`mj_zoom`、`mj_variation` 各一次。各自的当前价格见 `everyapi models pricing`。被 Midjourney 拒绝或执行失败的任务会退款。

### 任务比较慢时

任务通常一分钟内完成，Midjourney 排队多时会更久。命令最多等 10 分钟。超时后任务仍在 Midjourney 那边继续运行，稍后可以取回，不会重复扣费：

```
everyapi image mj wait <任务ID>
```

### 参数

`-o`/`--out`、`--group` 和 `--json` 的用法和普通模型一样。加 `--json` 时会输出任务 ID、产生它的操作、保存路径、图片 URL 和可用操作，在脚本里串联步骤最方便：

```
everyapi image mj "一只红狐狸" --json | jq -r .task_id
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

提示词本身以 `action` 或 `wait` 开头时，放在 `--` 之后：`everyapi image mj -- action figure on a shelf`。

### 在网页上接着操作

CLI 提交的任务就是你账号下的普通 Midjourney 任务，会出现在网页控制台创作页（https://app.everyapi.ai/create）的图片历史里，同样的操作在那里是按钮。网页上提交的任务也可以拿任务 ID 在 CLI 里继续，反过来一样。

## 不支持的功能

- Midjourney 的 Blend、Describe、Shorten，以及 Discord 里会弹出对话框的按钮：Vary (Region) 和 Custom Zoom。
- Midjourney 的 Animate 和视频，以及只有视频接口的模型。
- 在 `everyapi image -m` 里用 Midjourney 模型：它们只能通过 `everyapi image mj` 使用。

## 出错时

- `账号上没有可用的中转 API key`：在控制台创建一个 API key，然后重新运行 `everyapi auth login`。
- `中转 API key 被拒绝`：key 已停用、过期或额度用尽。充值，或用 `everyapi token switch` 换一个 key。
- 提示这个模型没有可用渠道：你的 key 所在分组不提供这个模型，`everyapi image models` 会列出它提供的。
- Midjourney 任务以 `失败：...` 结束：通常是 Midjourney 不允许这个提示词，原因按 Midjourney 给出的原样打印。
