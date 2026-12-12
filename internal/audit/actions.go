package audit

import (
	"strings"
	"unicode"

	"github.com/6586x57890143/merlin/internal/core"
)

// meta is how one audit action is presented: what it is called in the embed
// title, and how severe it is.
type meta struct {
	title string
	color int
	// mood overrides the colour-derived face. Only set where the palette
	// cannot express the distinction, matching core.SetMood's own rule.
	mood core.Mood
}

// actions is the presentation table.
//
// It exists because the embed used to title itself with the raw action
// string, so a moderator scrolling the audit channel read
// "config.permission_tier_set" and "rotation.channel_deleted" as equally
// weighted lines of code. The colour was ColorSuccess for every single entry,
// including permanent channel deletion, so the one visual cue the format has
// was actively misleading.
//
// A table can drift from the call sites; a purely mechanical de-dot would
// never drift but reads worse everywhere. This takes the table and backs it
// with the mechanical version (humanize below), so a missing entry degrades
// to something readable rather than to something wrong or blank. That makes
// an unlisted action a polish gap noticed at leisure instead of a bug, which
// is the right severity: nothing here changes what is stored, only how it is
// shown.
var actions = map[string]meta{
	// Irreversible. These are the entries somebody goes looking for after
	// content is gone, and they should not look like routine bookkeeping.
	"archive.deleted":          {title: "Archive permanently deleted", color: core.ColorError},
	"rotation.channel_deleted": {title: "Rotating channel deleted", color: core.ColorError},

	// Restrictive or removing.
	"roles.jail":                 {title: "Member jailed", color: core.ColorWarning},
	"roles.jail_bulk":            {title: "Members jailed", color: core.ColorWarning},
	"roles.jail_pending":         {title: "Member sentenced in absentia", color: core.ColorWarning},
	"roles.jail_reapplied":       {title: "Jail applied on arrival", color: core.ColorWarning},
	"roles.jail_resentenced":     {title: "Jail sentence moved", color: core.ColorWarning},
	"roles.vacation":             {title: "Member sent on vacation", color: core.ColorWarning},
	"roles.vacation_bulk":        {title: "Members sent on vacation", color: core.ColorWarning},
	"roles.vacation_pending":     {title: "Member booked a vacation in absentia", color: core.ColorWarning},
	"roles.vacation_resentenced": {title: "Vacation moved", color: core.ColorWarning},
	"roles.transferred":          {title: "Moved between jail and vacation", color: core.ColorWarning},

	// internal/plugins/aimod. Colours track what actually happened to the
	// message, not how serious the policy area was: a moderator scanning
	// this channel needs to find the irreversible ones, and a removal is
	// irreversible whether it was a slur or a phishing link.
	"aimod.remove":         {title: "AI moderation: message removed", color: core.ColorError},
	"aimod.rewrite":        {title: "AI moderation: message rewritten", color: core.ColorWarning},
	"aimod.rewrite_failed": {title: "AI moderation: rewrite failed, message removed", color: core.ColorError},
	"aimod.flagged":        {title: "AI moderation: message flagged", color: core.ColorWarning},
	"aimod.sanctioned":     {title: "AI moderation: member jailed", color: core.ColorError},
	// Contests. Nothing here is destructive: the worst a contest does is
	// create a channel and post in it, and cancelling deliberately deletes
	// nothing. So the palette runs info for routine, success for anything
	// that hands somebody something, and warning only for calling one off,
	// which is the entry a mod scrolls back for.
	"contest.created":        {title: "Contest: started", color: core.ColorInfo},
	"contest.phase_advanced": {title: "Contest: moved to the next phase early", color: core.ColorInfo},
	"contest.cancelled":      {title: "Contest: called off", color: core.ColorWarning},
	"contest.configured":     {title: "Contest: setup changed", color: core.ColorInfo},
	// The prize entries name the prize and the people, never the code. The
	// ciphertext lives in contest_prizes and the plaintext exists for the
	// length of one direct message.
	"contest.prize_pledged": {title: "Contest: prize pledged", color: core.ColorSuccess},
	"contest.prize_awarded": {title: "Contest: prize handed over", color: core.ColorSuccess},

	"aimod.abuse_detected":   {title: "AI moderation: scan budget abuse", color: core.ColorWarning},
	"aimod.undone":           {title: "AI moderation: reversed by a moderator", color: core.ColorSuccess},
	"aimod.budget_exhausted": {title: "AI moderation: daily budget spent", color: core.ColorWarning},
	"aimod.funding_low":      {title: "AI moderation: credit running low", color: core.ColorWarning},
	"aimod.funding_received": {title: "AI moderation: tip jar received a donation", color: core.ColorSuccess},
	// Warning rather than info, and deliberately so: this is where donated
	// money goes, nothing sent on chain can be recovered, and the entry is
	// what a server reads to notice a payout address it did not expect.
	"aimod.funding_address_changed": {title: "AI moderation: tip jar address changed", color: core.ColorWarning},
	"aimod.funding_cleared":         {title: "AI moderation: tip jar removed", color: core.ColorInfo},
	"aimod.dryrun":                  {title: "AI moderation: would have acted", color: core.ColorInfo, mood: core.MoodIdle},
	"aimod.key_set":                 {title: "AI moderation: API key set", color: core.ColorSuccess},
	"aimod.mode_set":                {title: "AI moderation: mode changed", color: core.ColorWarning},
	"aimod.policy_set":              {title: "AI moderation: policy changed", color: core.ColorWarning},
	"aimod.sanction_action_set":     {title: "AI moderation: sanction response changed", color: core.ColorWarning},
	"aimod.budget_set":              {title: "AI moderation: budget changed", color: core.ColorSuccess},
	"aimod.evidence_set":            {title: "AI moderation: evidence retention changed", color: core.ColorWarning},
	"aimod.models_set":              {title: "AI moderation: models changed", color: core.ColorSuccess},
	"aimod.exempt_channel":          {title: "AI moderation: channel exemption changed", color: core.ColorSuccess},
	"aimod.exempt_role":             {title: "AI moderation: role exemption changed", color: core.ColorSuccess},
	"aimod.optin_changed":           {title: "AI moderation: sanction opt-in changed", color: core.ColorWarning},
	// The member opt-out. Both are warnings rather than successes and neither
	// is a mistake: one member choosing to be unread is a hole in the filter
	// worth a moderator noticing, and the guild switch that makes it possible
	// is the more consequential of the two.
	"aimod.optout_changed":     {title: "AI moderation: member opt-out changed", color: core.ColorWarning},
	"aimod.member_opt_out_set": {title: "AI moderation: member opt-out setting changed", color: core.ColorWarning},
	// The weekly self-review. Proposing is information; applying changes what
	// the filter does to real messages and is coloured like every other
	// policy change on this list.
	"aimod.calibration_proposed": {title: "AI moderation: calibration proposed", color: core.ColorInfo},
	"aimod.calibration_applied":  {title: "AI moderation: calibration applied", color: core.ColorWarning},
	"aimod.calibration_cleared":  {title: "AI moderation: calibration cleared", color: core.ColorSuccess},
	"aimod.calibration_mode_set": {title: "AI moderation: calibration mode changed", color: core.ColorWarning},
	"roles.jail_reasserted":      {title: "Jail reasserted (roles regranted)", color: core.ColorWarning},

	// internal/plugins/dragoman. A translation replaces what a member wrote,
	// so a softened one reads no louder than a plain one: aimod's own entry
	// says whether it broke a rule.
	"dragoman.translated":          {title: "Dragoman: message translated", color: core.ColorInfo},
	"dragoman.deleted":             {title: "Dragoman: translation deleted", color: core.ColorInfo},
	"dragoman.enabled_set":         {title: "Dragoman: translation switched", color: core.ColorWarning},
	"dragoman.model_set":           {title: "Dragoman: model changed", color: core.ColorInfo},
	"dragoman.member_controls_set": {title: "Dragoman: member controls switched", color: core.ColorWarning},
	"dragoman.channel_exempted":    {title: "Dragoman: channel left alone", color: core.ColorInfo},
	"dragoman.channel_included":    {title: "Dragoman: channel translated again", color: core.ColorInfo},
	"dragoman.optout_changed":      {title: "Dragoman: member opt-out changed", color: core.ColorInfo},
	"dragoman.dialect_set":         {title: "Dragoman: dialect picked", color: core.ColorWarning},
	"dragoman.dialect_removed":     {title: "Dragoman: dialect removed", color: core.ColorWarning},
	"dragoman.dialect_note":        {title: "Dragoman: dialect feedback", color: core.ColorInfo},
	"dragoman.dialect_undone":      {title: "Dragoman: dialect guide undone", color: core.ColorInfo},
	"dragoman.dialect_improved":    {title: "Dragoman: dialect guide improved", color: core.ColorInfo},

	// internal/plugins/recaps. Posting one is routine; what changes what
	// every recap reads is a warning.
	"recaps.posted":           {title: "Recaps: recap posted", color: core.ColorInfo},
	"recaps.enabled_set":      {title: "Recaps: switched", color: core.ColorWarning},
	"recaps.channel_exempted": {title: "Recaps: channel left out", color: core.ColorInfo},
	"recaps.channel_included": {title: "Recaps: channel read again", color: core.ColorInfo},
	"recaps.fresh_set":        {title: "Recaps: fresh window changed", color: core.ColorInfo},
	"recaps.focus_set":        {title: "Recaps: focus changed", color: core.ColorWarning},
	"recaps.optout_changed":   {title: "Recaps: member opt-out changed", color: core.ColorInfo},
	"recaps.notes_proposed":   {title: "Recaps: notes rewritten from feedback", color: core.ColorInfo},
	"recaps.notes_revised":    {title: "Recaps: new notes won", color: core.ColorWarning},
	"recaps.notes_kept":       {title: "Recaps: notes kept", color: core.ColorInfo},
	"recaps.notes_reset":      {title: "Recaps: notes reset", color: core.ColorWarning},

	// internal/plugins/rapsheet. A ban and a kick are the two things here
	// with no undo on Discord's side, so they read as errors; everything
	// that adds to a member's record is a warning; what settles or corrects
	// the record is success; configuration is information.
	"rapsheet.ban":                  {title: "Rapsheet: member banned", color: core.ColorError},
	"rapsheet.kick":                 {title: "Rapsheet: member kicked", color: core.ColorError},
	"rapsheet.timeout":              {title: "Rapsheet: member timed out", color: core.ColorWarning},
	"rapsheet.warn":                 {title: "Rapsheet: member warned", color: core.ColorWarning},
	"rapsheet.escalated":            {title: "Rapsheet: ladder consequence applied", color: core.ColorWarning},
	"rapsheet.note":                 {title: "Rapsheet: note added", color: core.ColorInfo},
	"rapsheet.unban":                {title: "Rapsheet: ban lifted", color: core.ColorSuccess},
	"rapsheet.void":                 {title: "Rapsheet: entry voided", color: core.ColorSuccess},
	"rapsheet.edit":                 {title: "Rapsheet: entry reason edited", color: core.ColorInfo},
	"rapsheet.suggestion_dismissed": {title: "Rapsheet: ladder suggestion dismissed", color: core.ColorInfo},
	"rapsheet.linked":               {title: "Rapsheet: accounts linked", color: core.ColorWarning},
	"rapsheet.unlinked":             {title: "Rapsheet: account unlinked", color: core.ColorInfo},
	"rapsheet.configured":           {title: "Rapsheet: configuration changed", color: core.ColorInfo},
	"roles.script_enabled":          {title: "Script turned on", color: core.ColorWarning},
	"roles.script_disabled":         {title: "Script turned off", color: core.ColorWarning},
	"roles.eternal_added":           {title: "Eternal role added", color: core.ColorWarning},
	"roles.eternal_removed":         {title: "Eternal role removed", color: core.ColorInfo},
	"roles.eternal_reassigned":      {title: "Eternal role: given back", color: core.ColorWarning},
	"roles.eternal_recreated":       {title: "Eternal role: recreated", color: core.ColorWarning},
	"roles.join_role_changed":       {title: "Join role edited in Discord", color: core.ColorWarning},
	"roles.join_role_deleted":       {title: "Join role deleted in Discord", color: core.ColorError},
	"roles.zip":                     {title: "Members zipped", color: core.ColorInfo},
	"roles.rezippened":              {title: "The rezippening", color: core.ColorInfo},
	"roles.rezip_skipped":           {title: "Rezippening skipped", color: core.ColorWarning},
	"roles.zip_copy_made":           {title: "Zip: bag made", color: core.ColorWarning},
	"roles.zip_bag_emptied":         {title: "Zip: deleted bag emptied", color: core.ColorWarning},
	"rotation.remove":               {title: "Channel rotation removed", color: core.ColorWarning},
	"config.admin_removed":          {title: "Admin removed", color: core.ColorWarning},
	"config.mod_role_removed":       {title: "Mod role removed", color: core.ColorWarning},
	"config.permission_revoked":     {title: "Permission grant revoked", color: core.ColorWarning},
	"config.permission_blocked":     {title: "Permission denied", color: core.ColorWarning},
	"config.writes_paused":          {title: "Write pause changed", color: core.ColorWarning},

	// Granting or restoring.
	"roles.release":                 {title: "Member released", color: core.ColorSuccess},
	"roles.grant":                   {title: "Role granted", color: core.ColorSuccess},
	"rolemenus.created":             {title: "Role menu created", color: core.ColorInfo},
	"rolemenus.configured":          {title: "Role menu changed", color: core.ColorInfo},
	"rolemenus.posted":              {title: "Role menu posted", color: core.ColorInfo},
	"rolemenus.deleted":             {title: "Role menu deleted", color: core.ColorWarning},
	"rolemenus.role_pruned":         {title: "Role menu: deleted role removed", color: core.ColorWarning},
	"rolemenus.joined":              {title: "Faction joined", color: core.ColorSuccess},
	"rolemenus.switched":            {title: "Faction switched", color: core.ColorInfo},
	"rolemenus.left":                {title: "Faction left", color: core.ColorInfo},
	"rolemenus.moved":               {title: "Role menu roles given by a moderator", color: core.ColorInfo},
	"rolemenus.cleared":             {title: "Role menu roles taken by a moderator", color: core.ColorWarning},
	"rolemenus.adopted":             {title: "Faction holders adopted", color: core.ColorInfo},
	"rolemenus.restored":            {title: "Faction roles given back", color: core.ColorInfo},
	"rolemenus.requirement_lost":    {title: "Role menu: roles taken with their requirement", color: core.ColorWarning},
	"roles.supporter_grant":         {title: "Supporter role given", color: core.ColorSuccess},
	"roles.supporter_renew":         {title: "Supporter role renewed", color: core.ColorSuccess},
	"config.admin_added":            {title: "Admin added", color: core.ColorSuccess},
	"config.mod_role_added":         {title: "Mod role added", color: core.ColorSuccess},
	"config.permission_granted":     {title: "Permission granted", color: core.ColorSuccess},
	"config.permission_unblocked":   {title: "Permission un-denied", color: core.ColorSuccess},
	"config.setup":                  {title: "Setup step completed", color: core.ColorSuccess},
	"config.plugin_enabled":         {title: "Plugin enabled", color: core.ColorSuccess},
	"rotation.add":                  {title: "Channel rotation configured", color: core.ColorSuccess},
	"rotation.archive_role_allowed": {title: "Archive access granted to role", color: core.ColorSuccess},

	// Routine.
	"channel.rotated":               {title: "Channel rotated", color: core.ColorInfo},
	"rotation.edit":                 {title: "Rotation settings changed", color: core.ColorInfo},
	"rotation.sticky":               {title: "Sticky messages changed", color: core.ColorInfo},
	"rotation.archive_role_removed": {title: "Archive access removed from role", color: core.ColorWarning},
	// Drift correction, recorded only when the periodic check actually had to
	// change something. Info, not warning: an admin adding a role to the
	// archive category by hand is a normal thing to do, and this line is how
	// they find out the bot took it back off again.
	"rotation.archive_perms_fixed":   {title: "Archive permissions resynced", color: core.ColorInfo},
	"config.imported":                {title: "Legacy config imported", color: core.ColorInfo},
	"config.permission_tier_set":     {title: "Required tier changed", color: core.ColorInfo},
	"config.permission_tier_cleared": {title: "Required tier reset", color: core.ColorInfo},
	"config.plugin_disabled":         {title: "Plugin disabled", color: core.ColorWarning},
	"roles.configure_jail_channels":  {title: "Jail channel allowlist changed", color: core.ColorInfo},

	// Dry run. Reported as warnings so they stand out from real actions, but
	// wearing the idle face rather than the alarmed one: a bot in dry-run is
	// doing exactly what it was told. Same reasoning, and the same mechanism,
	// as /config pause and /config dryrun.
	"rotation.dryrun":       {title: "Rotation skipped (dry run)", color: core.ColorWarning, mood: core.MoodIdle},
	"archive.dryrun":        {title: "Archive deletion skipped (dry run)", color: core.ColorWarning, mood: core.MoodIdle},
	"config.writes_dry_run": {title: "Dry-run mode changed", color: core.ColorWarning, mood: core.MoodIdle},
}

// metaFor returns how to present action, falling back to a mechanical
// rendering for anything the table has not been told about.
//
// The unlisted default is ColorInfo on purpose. Claiming success for
// something the code does not recognise would be a lie in the direction that
// matters least visibly, and claiming an error would cry wolf over what is
// most likely a benign new config action. Info is the honest middle, and it
// is also a quiet signal that the table wants a row.
func metaFor(action string) meta {
	if m, ok := actions[action]; ok {
		return m
	}
	return meta{title: humanize(action), color: core.ColorInfo}
}

// humanize turns a dotted action key into something readable:
// "config.mod_role_added" becomes "Config: mod role added".
//
// It keeps the namespace rather than dropping to the last segment, because
// "Added" on its own is genuinely ambiguous in a channel carrying config,
// rotation and roles entries side by side.
//
// It never returns an empty string for a non-empty input, which is the
// property that matters: the title is the only thing distinguishing one audit
// entry from another, and a blank one would be strictly worse than the raw
// dotted key this replaced.
func humanize(action string) string {
	if action == "" {
		return "Audit entry"
	}
	namespace, rest, found := strings.Cut(action, ".")
	if !found {
		return upperFirst(strings.ReplaceAll(namespace, "_", " "))
	}
	rest = strings.ReplaceAll(strings.ReplaceAll(rest, ".", " "), "_", " ")
	if rest == "" {
		return upperFirst(namespace)
	}
	return upperFirst(namespace) + ": " + rest
}

func upperFirst(s string) string {
	if s == "" {
		return s
	}
	r := []rune(s)
	r[0] = unicode.ToUpper(r[0])
	return string(r)
}
