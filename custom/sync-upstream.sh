#!/usr/bin/env bash
# 把上游更新同步到本 fork 的 custom 分支。
#
# 策略：master 永远是上游的原样镜像（只快进，不加任何本仓库提交）；
# custom 在 master 之上，只装我们自己的提交。同步 = master 快进到
# upstream/master，然后把 custom 的提交 rebase 或 merge 上去。
#
# 用法：
#   ./custom/sync-upstream.sh              fetch + 快进 master + 同步 custom（auto：未推送用 rebase，已跟踪远端用 merge）
#   ./custom/sync-upstream.sh --mode=merge 强制 merge（不改写已推送历史）
#   ./custom/sync-upstream.sh --mode=rebase 强制 rebase（仅未推送的分支）
#   ./custom/sync-upstream.sh --check      同步前/后跑 make check（codes-verify+gofmt+vet）
#   ./custom/sync-upstream.sh --push       同步后推到 origin（须已配置自己的 fork 远端）
#   ./custom/sync-upstream.sh --dry-run    只 fetch 并报告落后/领先，不改任何分支
set -euo pipefail
cd "$(dirname "$0")/.."

MODE=auto CHECK=0 PUSH=0 DRY=0
for arg in "$@"; do
  case "$arg" in
    --mode=auto|--mode=rebase|--mode=merge) MODE="${arg#--mode=}" ;;
    --check) CHECK=1 ;;
    --push) PUSH=1 ;;
    --dry-run) DRY=1 ;;
    *) echo "未知参数: $arg" >&2; exit 2 ;;
  esac
done

die() { echo "错误: $*" >&2; exit 1; }

command -v git >/dev/null || die "找不到 git"
git remote get-url upstream >/dev/null 2>&1 || die "没有 upstream 远端，先运行: git remote add upstream https://github.com/miracleEverywhere/dst-management-platform-api.git"
[ -z "$(git status --porcelain)" ] || die "工作区不干净，先提交或暂存：$(git status --short | head -5)"

echo "==> fetch upstream"
git fetch upstream --tags --prune

if [ "$DRY" = 1 ]; then
  echo "master 落后 upstream/master: $(git rev-list --count master..upstream/master) 个提交"
  echo "custom 领先 master(本地旧基线): $(git rev-list --count master..custom 2>/dev/null || echo '?') 个提交"
  echo "本次上游新提交改动的文件（冲突风险面）："
  git diff --stat master..upstream/master | tail -5
  exit 0
fi

echo "==> 快进 master 到 upstream/master（master 不放任何自有提交）"
git switch master
git merge --ff-only upstream/master

if [ "$MODE" = auto ]; then
  if git rev-parse --abbrev-ref --symbolic-full-name custom@{upstream} >/dev/null 2>&1; then
    MODE=merge
    echo "custom 已有远端跟踪分支，使用 merge 模式避免改写已推送历史"
  else
    MODE=rebase
  fi
fi

echo "==> 把 custom 同步到新 master（$MODE）＋ 自动备份分支"
BACKUP="custom-backup-$(date +%Y%m%d-%H%M%S)"
git branch "$BACKUP" custom
echo "    备份分支: $BACKUP（同步出问题时 git switch $BACKUP 还原）"
git switch custom
if [ "$MODE" = rebase ]; then
  git rebase master
else
  git merge --no-edit -m "merge: upstream/master into custom" master
fi

if [ "$CHECK" = 1 ]; then
  echo "==> make check"
  make check
fi

if [ "$PUSH" = 1 ]; then
  git remote get-url origin >/dev/null 2>&1 || die "没有 origin 远端（自己的 fork），跳过推送。先建 fork 并 git remote add origin <fork 地址>"
  echo "==> 推送 custom 到 origin"
  git push origin custom
fi

echo "完成。custom 现在基于 $(git rev-parse --short master)（upstream 镜像），备份分支 $BACKUP。"
echo "本地改动足迹（相对上游）："
git diff --stat upstream/master...custom | tail -3
