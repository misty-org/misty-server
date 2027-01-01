package permit

import "maps"

// Group is what kind of thing a right is. A screen sets seven switches, and a rule may still name one right.
type Group string

const (
	See    Group = "see"
	Make   Group = "make"
	Change Group = "change"
	Delete Group = "delete"
	Share  Group = "share"
	Manage Group = "manage"
	Run    Group = "run"
	// Named is for what no switch may give away. Only a rule that names the right does.
	Named Group = "named"
)

// rights is everything a permit can speak about. Anything else is refused. The app has the same table, and cases.json
// holds both to it.
var rights = map[string]Group{
	// What people hold in a Space.
	"administrator":             Named,
	"agent_rules.manage":        Manage,
	"analytics.view":            See,
	"artifacts.manage":          Manage,
	"artifacts.write":           Change,
	"attachments.upload":        Make,
	"audit_log.view":            See,
	"channels.archive":          Manage,
	"channels.manage":           Manage,
	"direct.start":              Make,
	"emoji.manage":              Manage,
	"members.ban":               Manage,
	"members.remove":            Manage,
	"members.timeout":           Manage,
	"messages.manage":           Manage,
	"messages.mention_everyone": Share,
	"messages.pin":              Change,
	"messages.react":            Make,
	"messages.read":             See,
	"messages.write":            Make,
	"polls.manage":              Manage,
	"roles.manage":              Manage,
	"space.delete":              Delete,
	"space.invite":              Share,
	"space.leave":               Manage,
	"space.rename":              Change,
	"space.transfer":            Manage,
	"storage.view_own_usage":    See,
	"tasks.manage":              Manage,
	"teams.create":              Make,
	"threads.create":            Make,
	"threads.manage":            Manage,
	"threads.private":           Make,
	"voice.connect":             Make,
	"voice.deafen":              Manage,
	"voice.move":                Manage,
	"voice.mute":                Manage,
	"voice.screen":              Make,
	"voice.speak":               Make,
	"voice.video":               Make,

	// What every member has today without a name for it.
	"artifacts.read": See,
	"tasks.read":     See,

	// What agents do with their tools (`tools/rights.rs` in the app). A person has all of it on their own things.
	"agents.start":       Run,
	"apps.see":           See,
	"apps.use":           Change,
	"automations.change": Change,
	"bots.ask":           See,
	"bots.change":        Change,
	"bots.read":          See,
	"bots.write":         Make,
	"calendar.change":    Change,
	"calendar.read":      See,
	"chats.read":         See,
	"commands.run":       Run,
	"comments.write":     Make,
	"files.delete":       Delete,
	"files.read":         See,
	"files.write":        Change,
	"forge.write":        Share,
	"git.push":           Share,
	"git.push_main":      Manage,
	"hub.change":         Manage,
	"hub.read":           See,
	"memory.forget":      Delete,
	"memory.read":        See,
	"memory.write":       Make,
	"own_rules.change":   Manage,
	"secrets.use":        Run,
	"settings.change":    Change,
	"settings.read":      See,
	"sites.read":         See,
	"sites.use":          Change,
	"tasks.write":        Change,
	"workspaces.edit":    Change,
	"workspaces.push":    Share,
	"workspaces.read":    See,
	"workspaces.run":     Run,
	"worktrees.change":   Change,
}

// Rights is every right with its group.
func Rights() map[string]Group { return maps.Clone(rights) }
