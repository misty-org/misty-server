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

	// A person's own computer and rules. The other tools of the catalog join here when runs carry permits.
	"agents.start":     Run,
	"commands.run":     Run,
	"files.delete":     Delete,
	"files.read":       See,
	"files.write":      Change,
	"git.push":         Share,
	"git.push_main":    Manage,
	"own_rules.change": Manage,
}

// Rights is every right with its group.
func Rights() map[string]Group { return maps.Clone(rights) }
