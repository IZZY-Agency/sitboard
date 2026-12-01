package core

import (
	"github.com/IZZY-Agency/sitboard/internal/contract"
	"github.com/IZZY-Agency/sitboard/internal/leftover"
)

// copyLines gives a listed row with a local branch the lines it offers to
// copy (internal/leftover/command.go): the remove command when the list
// found the row in the safe class, otherwise why not and plain git lines.
// The command checks everything again when it runs; the list only decides
// which to offer. root is the clone's main checkout. A row without a local
// branch gets nothing: the branch on GitHub or GitLab is only linked.
func (b *Board) copyLines(item *contract.Leftover, it leftover.Item, root string) {
	item.GitLines = []string{}
	if it.Branch == "" {
		return
	}
	switch {
	case it.Waiting:
		item.NotSafe = contract.NotSafeInUse
	case it.Worktree != "" && it.Ignored > 0:
		item.NotSafe = contract.NotSafeIgnored
	case it.PR.HeadOID == "":
		item.NotSafe = contract.NotSafeNoHead
	case !it.AtHead:
		item.NotSafe = contract.NotSafeBehind
	case it.OtherDisk:
		item.NotSafe = contract.NotSafeOtherDisk
	case it.OddName:
		item.NotSafe = contract.NotSafeName
	case it.RefHook:
		item.NotSafe = contract.NotSafeHook
	case it.Namesake:
		item.NotSafe = contract.NotSafeNamesake
	case it.IgnoreCase:
		item.NotSafe = contract.NotSafeIgnoreCase
	default:
		item.RemoveCommand = leftover.RemoveCommand(b.opts.Self, b.home, root, it.Worktree, it.Branch, it.PR.HeadOID)
		if item.RemoveCommand != "" {
			return
		}
		item.NotSafe = contract.NotSafeNoCommand
	}
	if lines := leftover.GitLines(b.home, it.GitDir, it.Worktree, it.Branch); lines != nil {
		item.GitLines = lines
	}
}
