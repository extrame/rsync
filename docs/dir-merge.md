# dir-merge 过滤规则（`.` / `:` / `--filter=merge/dir-merge`）

对齐 `exclude.c` 的 per-directory merge 机制。基础过滤引擎（`include`/`exclude`/
`hide`/`show`/`protect`/`risk` + 修饰符）此前已支持，本次补齐从文件读取规则的
merge 家族——尤其是每个目录重新读取的 **dir-merge**（`:`）。

## 语法

```
-f ': .rsync-filter'          # per-dir merge：每个目录读 .rsync-filter
-f ':e .rsync-filter'         # e：merge 文件自身也排除（不传输）
-f ':n .rsync-filter'         # n：本目录规则不继承到子目录
-f ':w .filter'               # w：按空白分词（一行多个规则）
-f ':- .gitignore'            # -：文件内每行是纯 exclude 模式
-f ':+ .include-list'         # +：文件内每行是纯 include 模式
-f '. global.rules'           # merge：仅在传输根读取一次
--filter='dir-merge .rules'   # 长格式（注意是空格，不是逗号）
--filter='merge .rules'
```

`--include-from` / `--exclude-from` 仍是老式前缀（`- ` / `+ `），不含 merge 语义。

## 语义（与 native rsync 3.4.3 逐项对照验证）

- **继承**：普通规则（无 `n`）从父目录继承到所有更深层目录，按 basename/后缀匹配。
- **子目录优先**：子目录 merge 文件里的规则在父规则之前匹配（first-match-wins），
  因此 `-f ': .rsync-filter'` 里父写 `- *.tmp`、子写 `+ *.tmp` 时，子目录及其
  后代的 `*.tmp` 被重新包含。
- **`:n` no-inherit**：带此修饰符的 merge 规则只作用于加载它的那一层目录，
  不向子目录传播（native 实测：根 `- *.tmp` 排除根 tmp，但子/孙目录 tmp 保留）。
- **`:e` exclude-self**：merge 文件自身不进入传输列表。
- **路径锚定**：merge 文件里带前导 `/` 的模式锚定到该 merge 文件所在目录；
  普通模式保持全局匹配语义（对应 C 端 `XFLG_ANCHORED2ABS`）。
- **wire 转发**：merge 规则以 `:`/`n`/`w`/`e` 正确编码进 server 命令的规则串，
  对端（native 或 gosync daemon）可解析。

## 实现

- `lib/filter/merge.go`：`MergeStack`（目录规则栈 push/pop）、`loadMergeFile`
  （按模板解析文件行）、`anchoredRule`（前导 `/` 锚定）。
- `lib/filter/filter.go`：`Rule` 扩展 `MergeFile/PerDir/ExcludeSelf/NoInherit/
  WordSplit/NoPrefixesMerge/MergeName`；`ParseRule` 解析 `.`/`:`/长名与修饰符；
  `WirePrefix`/`WireStrings` 转发 merge 规则；`RuleSet.Check` 跳过 merge 模板
  （由 `MergeStack` 统一求值）。
- `lib/rsync/sender.go`：`collectFilesToSendPolicy` 在 `walkDir` 进入目录时
  `PushDir`、退出时 `PopDir`，过滤统一走 `MergeStack.Check`。

## 已知边界

- gosync 本地拷贝路径走 `flist.ScanDirectory`，不应用任何过滤规则（既有设计，
  过滤是 sender/remote 模式特性）。dir-merge 在 push（sender）路径生效，与
  upstream 一致。
- merge 文件里的嵌套 merge 规则（merge file 中再写 `:` 规则）未实现深度递归；
  常规 exclude/include/修饰符合法。
