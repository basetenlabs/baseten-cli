package help

import (
	"strings"

	"charm.land/fang/v2"
	"github.com/basetenlabs/baseten-cli/cmd"
)

// HelpTreeFlag is the name of the hidden persistent flag that, when set,
// appends the command tree under the command to help text.
const HelpTreeFlag = "help-tree"

// renderTreeSection produces the command tree section for def, rooted at path.
func renderTreeSection(path string, def cmd.Command, styles fang.Styles) string {
	var b strings.Builder
	b.WriteString(styles.Title.Render("command tree"))
	b.WriteString("\n")
	indent := strings.Repeat(" ", longPad)
	b.WriteString(indent + treeLabel(path, def) + "\n")
	writeTreeChildren(&b, def.Children, indent)
	return b.String()
}

// writeTreeChildren writes the visible parent commands among children as tree branches.
func writeTreeChildren(b *strings.Builder, children []cmd.Command, prefix string) {
	var parents []cmd.Command
	for _, c := range children {
		if !c.Hidden && len(c.Children) > 0 {
			parents = append(parents, c)
		}
	}
	for i, c := range parents {
		branch, indent := "├── ", "│   "
		if i == len(parents)-1 {
			branch, indent = "└── ", "    "
		}
		b.WriteString(prefix + branch + treeLabel(c.Name, c) + "\n")
		writeTreeChildren(b, c.Children, prefix+indent)
	}
}

// treeLabel renders name followed by def's visible leaf children on one line.
func treeLabel(name string, def cmd.Command) string {
	var leaves []string
	for _, c := range def.Children {
		if !c.Hidden && len(c.Children) == 0 {
			leaves = append(leaves, c.Name)
		}
	}
	if len(leaves) == 0 {
		return name
	}
	return name + ": " + strings.Join(leaves, ", ")
}
