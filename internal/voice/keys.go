package voice

// Key names one thing merlin can say. Adding a public-facing message means
// adding a Key here, a spec below, and a block of lines in lines/*.yaml.
// Anything missing from any of the three fails startup rather than shipping
// half-wired.
type Key string

const (
	// The six notices posted into a freshly rotated channel, one per
	// combination of the guild's chosen settings.Disclosure and whether it
	// keeps archives for a bounded window. rotation.introKey picks between
	// them; the required placeholders below are what stop a mode publishing
	// a fact the guild chose to withhold.
	//
	// KeyRotationIntroFull states the cadence and the deletion window.
	KeyRotationIntroFull Key = "rotation.intro.full"
	// KeyRotationIntroFullForever states the cadence where archives are kept
	// indefinitely, so there is no deletion window to state.
	KeyRotationIntroFullForever Key = "rotation.intro.full_forever"
	// KeyRotationIntroCadence states only how often the channel resets.
	KeyRotationIntroCadence Key = "rotation.intro.cadence"
	// KeyRotationIntroRetention states only how long the archive survives.
	KeyRotationIntroRetention Key = "rotation.intro.retention"
	// KeyRotationIntroRetentionForever is the retention-only notice where
	// archives are kept indefinitely: nothing is deleted, it moves out of
	// reach. No numbers to state, so no placeholders.
	KeyRotationIntroRetentionForever Key = "rotation.intro.retention_forever"
	// KeyRotationIntroGeneric states only that the channel rotated.
	KeyRotationIntroGeneric Key = "rotation.intro.generic"

	// KeyRotationHeadsUp warns the channel that is about to be rotated.
	KeyRotationHeadsUp Key = "rotation.headsup"
	// KeyRotationHeadsUpGeneric is the same warning without the countdown,
	// for a channel on generic disclosure: naming the remaining minutes
	// would hand over the rotation schedule the guild chose not to publish.
	KeyRotationHeadsUpGeneric Key = "rotation.headsup.generic"

	// KeyJailNotice and KeyReleaseNotice are DMs to the member concerned,
	// never channel posts.
	KeyJailNotice    Key = "moderation.jail"
	KeyReleaseNotice Key = "moderation.release"

	// Every key above and below that tells somebody when a sentence ends has
	// a *Forever twin for a sentence with no end date (/roles jail
	// duration:forever). The twins carry no {until}, and loadCatalog refuses
	// a placeholder outside a key's required set, so none of their lines can
	// promise an end that does not exist. roles.foreverKeys pairs them.
	KeyJailNoticeForever               Key = "moderation.jail_forever"
	KeyJailAnnounceForever             Key = "roles.jail_announce_forever"
	KeyVacationNoticeForever           Key = "vacation.notice_forever"
	KeyVacationAnnounceForever         Key = "vacation.announce_forever"
	KeyVacationFromJailForever         Key = "vacation.from_jail_forever"
	KeyVacationFromJailAnnounceForever Key = "vacation.from_jail_announce_forever"
	KeyVacationToJailForever           Key = "vacation.to_jail_forever"
	KeyVacationToJailAnnounceForever   Key = "vacation.to_jail_announce_forever"

	// KeyWarnNotice is the DM behind /rapsheet warn. Plain register: a
	// warning is the lightest thing on the ladder and the whole point of it
	// is to be understood, so the wording explains that this is on record
	// and nothing else has happened. The category and the moderator's reason
	// ride as embed fields.
	KeyWarnNotice Key = "moderation.warn"
	// KeyTimeoutNotice, KeyKickNotice, KeyBanNotice and KeyBanPermanentNotice
	// are the DMs behind /timeout, /kick and /ban. The ban ones
	// have to be sent before the ban lands: a banned member shares no server
	// with the bot and Discord refuses the DM. Plain register throughout.
	KeyTimeoutNotice      Key = "moderation.timeout"
	KeyKickNotice         Key = "moderation.kick"
	KeyBanNotice          Key = "moderation.ban"
	KeyBanPermanentNotice Key = "moderation.ban_permanent"
	// KeyStrikeNotice is the ladder's first rung: a member's record has
	// reached the notice band. No consequence beyond being told, which is
	// the point; it exists so the next rung is never the first they hear.
	KeyStrikeNotice Key = "moderation.strike_notice"

	// KeyAIModRemoved and KeyAIModRewritten are DMs to the member whose
	// message the AI moderation plugin acted on. Plain register, like the
	// jail notices above and for the same reason, with one thing on top:
	// nobody decided this by hand. A member reading it has just had
	// something they wrote taken down by software, with no person in the
	// loop, and the line has to carry that honestly rather than pretend a
	// moderator was involved. The reason and the original text ride along as
	// embed fields, so the wording never has to carry them.
	KeyAIModRemoved   Key = "moderation.aimod_removed"
	KeyAIModRewritten Key = "moderation.aimod_rewritten"

	// KeyJailAnnounce and KeyReleaseAnnounce are posted publicly into the
	// channel a jail or release command was run in, read by whoever else is
	// sitting in that channel rather than the member concerned. That is a
	// different audience from moderation.jail/moderation.release above, so
	// they run in the ordinary playful register instead of the plain one:
	// see PERSONA.md's "Where the character stops" for why that split is
	// deliberate rather than an oversight.
	KeyJailAnnounce    Key = "roles.jail_announce"
	KeyReleaseAnnounce Key = "roles.release_announce"

	// KeySupporterReminder is the DM a week before somebody's backing of
	// the birds ends. Plain register: it is about their money. {when} is
	// required because the date is the whole message; where to renew is a
	// code-authored field, never a line.
	KeySupporterReminder Key = "roles.supporter_reminder"

	// KeySupporterThanks is the card in a guild's system channel when
	// members first become supporters: one card a sync, naming them all.
	// {members} is required, since thanking nobody in particular is an ad.
	KeySupporterThanks Key = "roles.supporter_thanks"

	// The vacation script (roles/script_vacation.go): jail's shape in a
	// tropical flavour. The same DM/channel split as above: *.notice, *.over,
	// *.from_jail and *.to_jail are DMs to the member in the plain register,
	// the *_announce keys are channel posts in the playful one. from_jail
	// and to_jail are the transfers, jail to island and island to jail, in
	// that order; they carry {until} because a transfer always re-dates.
	KeyVacationNotice           Key = "vacation.notice"
	KeyVacationOver             Key = "vacation.over"
	KeyVacationAnnounce         Key = "vacation.announce"
	KeyVacationOverAnnounce     Key = "vacation.over_announce"
	KeyVacationFromJail         Key = "vacation.from_jail"
	KeyVacationFromJailAnnounce Key = "vacation.from_jail_announce"
	KeyVacationToJail           Key = "vacation.to_jail"
	KeyVacationToJailAnnounce   Key = "vacation.to_jail_announce"

	// The router's own refusals, which any member can trigger.
	KeyDenied         Key = "system.denied"
	KeyPluginDisabled Key = "system.plugin_disabled"
	KeyGuildOnly      Key = "system.guild_only"
	KeyStaleComponent Key = "system.stale_component"
	KeyBroken         Key = "system.broken"

	KeyPing Key = "system.ping"

	// The tip jar, shown by /aimod funding: a public surface, so the prose
	// around the numbers is hers. The wallet address, the balances and the
	// warning about who controls the wallet are deliberately NOT here. Line
	// selection is random and falls back silently, which is right for a
	// greeting and wrong for the one sentence telling somebody where their
	// money is about to go.
	KeyFundingAsk    Key = "funding.ask"
	KeyFundingThanks Key = "funding.thanks"
	KeyFundingLow    Key = "funding.low"
	KeyFundingDry    Key = "funding.dry"

	// Contests. Every one of these lands in a public channel in front of the
	// whole server rather than in front of one person, so they are all
	// playful: nothing here is a moderation outcome and nothing here is a
	// published policy, which is the pair of exceptions PERSONA.md carves
	// out. The facts that do matter (deadlines, entry counts, the prize
	// itself) are embed fields built in code beside these lines, for the
	// same reason funding.* keeps its numbers out of the catalog.
	KeyContestAnnounce        Key = "contest.announce"
	KeyContestSubmissionsOpen Key = "contest.submissions_open"
	KeyContestVotingOpen      Key = "contest.voting_open"
	KeyContestWinner          Key = "contest.winner"
	KeyContestNoEntries       Key = "contest.no_entries"
	KeyContestPrizePledged    Key = "contest.prize_pledged"
	// KeyContestTicker is the only one of these that does not land in
	// Discord: it is pushed to the gallery in the contest snapshot and runs
	// across the top of the page. It is in the catalog anyway, and not
	// written into the HTML, because the rule that merlin's words live in
	// one reviewable place does not stop being true when the surface is a
	// web page.
	KeyContestTicker Key = "contest.ticker"

	// Recaps (internal/plugins/recaps). The recap itself is written by a
	// model and checked in code; these are the lines around it. quiet is
	// posted for everyone when nothing of substance happened, and fresh is
	// told privately to whoever asked again soon after the last one, with a
	// link to it built in code beside the line.
	KeyRecapQuiet       Key = "recap.quiet"
	KeyRecapFresh       Key = "recap.fresh"
	KeyRecapOff         Key = "recap.off"
	KeyRecapWriting     Key = "recap.writing"
	KeyRecapNotHere     Key = "recap.not_here"
	KeyRecapUnavailable Key = "recap.unavailable"
	KeyRecapFailed      Key = "recap.failed"
	KeyRecapOptedOut    Key = "recap.opted_out"
	KeyRecapOptedIn     Key = "recap.opted_in"
	KeyRecapLimit       Key = "recap.limit"
	KeyRecapCantRead    Key = "recap.cant_read"
	KeyRecapThanks      Key = "recap.thanks"
	KeyRecapNotVotable  Key = "recap.not_votable"

	// The zip script (internal/plugins/roles/script_zip.go). unzipped and
	// not_zipped are said privately to whoever ran /unzip; countdown is the
	// public caption under the rezippening countdown.
	KeyZipUnzipped  Key = "zip.unzipped"
	KeyZipNotZipped Key = "zip.not_zipped"
	KeyZipCountdown Key = "zip.countdown"
	KeyZipOff       Key = "zip.off"
	KeyZipNudge     Key = "zip.nudge"
	KeyZipStaffBag  Key = "zip.staff_bag"
	KeyZipBusy      Key = "zip.busy"

	// Role menus (internal/plugins/rolemenus), said privately to whoever
	// picked. changed and unchanged lead a list of the roles that moved,
	// which is code-authored, not voiced: a line that named roles itself
	// could name the wrong ones. The rest say why nothing happened.
	KeyRoleMenuChanged    Key = "rolemenus.changed"
	KeyRoleMenuUnchanged  Key = "rolemenus.unchanged"
	KeyRoleMenuCooldown   Key = "rolemenus.cooldown"
	KeyRoleMenuNeeds      Key = "rolemenus.needs"
	KeyRoleMenuFull       Key = "rolemenus.full"
	KeyRoleMenuRestricted Key = "rolemenus.restricted"
	KeyRoleMenuRefused    Key = "rolemenus.refused"
	KeyRoleMenuSlow       Key = "rolemenus.slow"
	KeyRoleMenuWelcome    Key = "rolemenus.welcome"
)

// Register is how much personality a surface gets.
type Register int

const (
	// RegisterPlayful is merlin's ordinary voice: casual, lowercase, the
	// occasional emoji. Everything ambient that a member bumps into.
	RegisterPlayful Register = iota
	// RegisterPlain is for moderation outcomes. Still her, still warm, but
	// it explains rather than jokes. A punchline aimed at someone who has
	// just been punished is what turns a moderation action into a
	// screenshot, and the person reading it is having a bad minute already.
	RegisterPlain
)

// Discord's own ceilings, for reference. The per-key limits below are far
// lower on purpose: these messages are read in passing, and a wall of text
// in a chat channel is ignored no matter how well it is written.
const (
	maxMessageContent   = 2000
	maxEmbedDescription = 4096
)

// minLinesPerKey is how much variety a key has to carry before it counts as
// varied. Two lines alternating is arguably worse than one line repeating,
// because the alternation itself becomes the pattern people notice.
//
// It was four, which was enough to prove the mechanism and not enough to
// survive contact with a busy server. A channel on a six hour rotation burns
// through four intro lines in a day, and a refusal that any member can
// trigger by clicking the wrong button is repeated far more often than that.
// Eight is the floor; the keys people actually see hourly carry twelve to
// fourteen. Raising this is what turns "add a few more lines" into something
// the build checks rather than something that quietly rots.
const minLinesPerKey = 8

// spec is the contract a key's lines must satisfy, checked at startup.
type spec struct {
	register Register
	// required placeholders must appear in every single line. This is the
	// mechanism that keeps the retention disclosure from being written out
	// of existence by someone adding a line they thought was funnier.
	required []string
	// optional placeholders may appear. Anything outside required plus
	// optional is a typo ({cadance}) and fails the build.
	//
	// No spec sets this, and that emptiness is load bearing rather than an
	// oversight. It is what makes the rotation disclosure modes enforceable:
	// because a placeholder outside required-plus-optional is rejected, a
	// line that slipped {retention} into rotation.intro.cadence fails to
	// boot instead of publishing a deletion window the guild deliberately
	// withheld. Adding a placeholder here weakens that guarantee for the key
	// it is added to, so do it knowingly.
	optional []string
	maxLen   int
	// fallback is compiled in, and is what gets said if the catalog somehow
	// cannot render at runtime. It carries the same required placeholders,
	// so the guarantee survives even total catalog failure. Deliberately
	// the plainest possible wording: it exists to be correct, not good.
	fallback string
}

// specs is the whole contract, in one table, on purpose. Reading this
// should tell you everything merlin can say and what each line owes.
var specs = map[Key]spec{
	KeyRotationIntroFull: {
		register: RegisterPlayful,
		// Both of these are the actual published retention policy. spec.MD
		// section 6 step 7 exists to make this statement, and the code has
		// already got it wrong once by reporting the rotation cadence as
		// though it were the deletion window (see rotation/templates.go).
		// Requiring both in every line is what lets the wording vary freely
		// without the promise varying with it.
		required: []string{"cadence", "retention"},
		maxLen:   maxEmbedDescription,
		fallback: "this channel resets every {cadence}. anything archived is kept {retention} and then permanently deleted.",
	},
	KeyRotationIntroFullForever: {
		register: RegisterPlayful,
		required: []string{"cadence"},
		maxLen:   maxEmbedDescription,
		fallback: "this channel resets every {cadence}. the old channel is archived where only the moderators can reach it.",
	},
	// The narrower disclosure modes rely on the *other* half of the
	// placeholder contract: loadCatalog rejects any placeholder a key does
	// not require, so a line that slipped {retention} into a cadence-only
	// key fails the build rather than publishing a deletion window the guild
	// deliberately withheld. The omission is the feature here, so it is
	// enforced exactly as hard as the inclusion is above.
	KeyRotationIntroCadence: {
		register: RegisterPlayful,
		required: []string{"cadence"},
		maxLen:   maxEmbedDescription,
		fallback: "this channel resets every {cadence}.",
	},
	KeyRotationIntroRetention: {
		register: RegisterPlayful,
		required: []string{"retention"},
		maxLen:   maxEmbedDescription,
		fallback: "anything archived from this channel is kept {retention} and then permanently deleted.",
	},
	KeyRotationIntroRetentionForever: {
		register: RegisterPlayful,
		maxLen:   maxEmbedDescription,
		fallback: "the old channel is archived where only the moderators can reach it, and nothing on it is deleted.",
	},
	KeyRotationIntroGeneric: {
		register: RegisterPlayful,
		maxLen:   maxEmbedDescription,
		fallback: "this channel has rotated. this is the new one.",
	},

	KeyRotationHeadsUp: {
		register: RegisterPlayful,
		required: []string{"when"},
		// maxEmbedDescription rather than maxMessageContent: the heads-up is
		// posted as an embed description now, matching the intro notice it
		// precedes in the same channel.
		maxLen:   maxEmbedDescription,
		fallback: "heads up: this channel resets in {when}.",
	},
	KeyRotationHeadsUpGeneric: {
		register: RegisterPlayful,
		maxLen:   maxEmbedDescription,
		fallback: "heads up: this channel resets shortly.",
	},

	KeyJailNotice: {
		register: RegisterPlain,
		required: []string{"guild", "until"},
		// The reason, when a mod gave one, is attached as its own embed
		// field rather than substituted into the sentence. A placeholder
		// that is only sometimes supplied would make every line carrying it
		// fall back on the occasions it is missing, which is the worst of
		// both: the variety disappears exactly when the message matters
		// most, and nothing says why.
		maxLen:   maxEmbedDescription,
		fallback: "you have been jailed in {guild}. your roles are saved and come back {until}.",
	},
	KeyReleaseNotice: {
		register: RegisterPlain,
		required: []string{"guild"},
		maxLen:   maxEmbedDescription,
		fallback: "you are out. your roles in {guild} have been restored.",
	},
	KeyWarnNotice: {
		register: RegisterPlain,
		required: []string{"guild"},
		maxLen:   maxEmbedDescription,
		fallback: "a moderator in {guild} has given you a warning. it is on record, and nothing else has happened. the reason is below.",
	},
	KeyTimeoutNotice: {
		register: RegisterPlain,
		required: []string{"guild", "until"},
		maxLen:   maxEmbedDescription,
		fallback: "you have been timed out in {guild}. you can read but not post, and it ends {until}. the reason is below.",
	},
	KeyKickNotice: {
		register: RegisterPlain,
		required: []string{"guild"},
		maxLen:   maxEmbedDescription,
		fallback: "you have been removed from {guild}. this is not a ban: you can rejoin with an invite. the reason is below.",
	},
	KeyBanNotice: {
		register: RegisterPlain,
		required: []string{"guild", "until"},
		maxLen:   maxEmbedDescription,
		fallback: "you have been banned from {guild}. the ban is temporary and lifts {until}. the reason is below.",
	},
	KeyBanPermanentNotice: {
		register: RegisterPlain,
		required: []string{"guild"},
		maxLen:   maxEmbedDescription,
		fallback: "you have been banned from {guild}. the reason is below.",
	},
	KeyStrikeNotice: {
		register: RegisterPlain,
		required: []string{"guild"},
		maxLen:   maxEmbedDescription,
		fallback: "a note from {guild}: your moderation record there has built up to the point where the next thing on it carries a consequence. no consequence yet. this is the heads-up. `/rapsheet me` in the server shows the record.",
	},

	KeyAIModRemoved: {
		register: RegisterPlain,
		required: []string{"guild"},
		maxLen:   maxEmbedDescription,
		fallback: "a message you posted in {guild} was removed automatically, because it matched one of Discord's own rules. no moderator saw it first.",
	},
	KeyAIModRewritten: {
		register: RegisterPlain,
		required: []string{"guild"},
		maxLen:   maxEmbedDescription,
		fallback: "part of a message you posted in {guild} was edited out automatically, because it matched one of Discord's own rules. the rest of it is still there.",
	},

	KeyJailAnnounce: {
		register: RegisterPlayful,
		// until, not duration: matching KeyJailNotice's own {until}, this is
		// Discord's own relative timestamp markup so the channel post and
		// the DM describe the same moment the same way, each reader seeing
		// it rendered in their own timezone.
		required: []string{"members", "until"},
		// maxMessageContent, not maxEmbedDescription: this is posted as
		// plain message content (announce.go), not an embed, so the real
		// ceiling is Discord's 2000-byte message limit, not the 4096-byte
		// embed description one.
		maxLen:   maxMessageContent,
		fallback: "{members} has been jailed. back {until}.",
	},
	KeySupporterThanks: {
		register: RegisterPlayful,
		required: []string{"members"},
		maxLen:   maxEmbedDescription,
		fallback: "{members} backed the birds. thank you.",
	},

	KeySupporterReminder: {
		register: RegisterPlain,
		required: []string{"when"},
		maxLen:   maxEmbedDescription,
		fallback: "your backing of the birds ends {when}. nothing renews by itself.",
	},

	KeyReleaseAnnounce: {
		register: RegisterPlayful,
		required: []string{"members"},
		maxLen:   maxMessageContent,
		fallback: "{members} has been released.",
	},

	KeyVacationNotice: {
		register: RegisterPlain,
		required: []string{"guild", "until"},
		maxLen:   maxEmbedDescription,
		fallback: "you have been sent on vacation in {guild}. your roles are saved and come back {until}.",
	},
	KeyVacationOver: {
		register: RegisterPlain,
		required: []string{"guild"},
		maxLen:   maxEmbedDescription,
		fallback: "your vacation in {guild} is over. your roles have been restored.",
	},
	KeyVacationAnnounce: {
		register: RegisterPlayful,
		required: []string{"members", "until"},
		maxLen:   maxMessageContent,
		fallback: "{members} has been sent on vacation. back {until}.",
	},
	KeyVacationOverAnnounce: {
		register: RegisterPlayful,
		required: []string{"members"},
		maxLen:   maxMessageContent,
		fallback: "{members} is back from vacation.",
	},
	KeyVacationFromJail: {
		register: RegisterPlain,
		required: []string{"guild", "until"},
		maxLen:   maxEmbedDescription,
		fallback: "you have been moved from jail to vacation in {guild}. your roles are still saved and come back {until}.",
	},
	KeyVacationFromJailAnnounce: {
		register: RegisterPlayful,
		required: []string{"members", "until"},
		maxLen:   maxMessageContent,
		fallback: "{members} has been moved from jail to vacation. back {until}.",
	},
	KeyVacationToJail: {
		register: RegisterPlain,
		required: []string{"guild", "until"},
		maxLen:   maxEmbedDescription,
		fallback: "your vacation in {guild} is over early: you have been moved to jail. your roles are still saved and come back {until}.",
	},
	KeyVacationToJailAnnounce: {
		register: RegisterPlayful,
		required: []string{"members", "until"},
		maxLen:   maxMessageContent,
		fallback: "{members} has been moved from vacation to jail. back {until}.",
	},

	KeyJailNoticeForever: {
		register: RegisterPlain,
		required: []string{"guild"},
		maxLen:   maxEmbedDescription,
		fallback: "you have been jailed in {guild} with no end date. your roles are saved and come back when a moderator releases you.",
	},
	KeyJailAnnounceForever: {
		register: RegisterPlayful,
		required: []string{"members"},
		maxLen:   maxMessageContent,
		fallback: "{members} has been jailed until further notice.",
	},
	KeyVacationNoticeForever: {
		register: RegisterPlain,
		required: []string{"guild"},
		maxLen:   maxEmbedDescription,
		fallback: "you have been sent on vacation in {guild} with no end date. your roles are saved and come back when a moderator brings you back.",
	},
	KeyVacationAnnounceForever: {
		register: RegisterPlayful,
		required: []string{"members"},
		maxLen:   maxMessageContent,
		fallback: "{members} has been sent on vacation until further notice.",
	},
	KeyVacationFromJailForever: {
		register: RegisterPlain,
		required: []string{"guild"},
		maxLen:   maxEmbedDescription,
		fallback: "you have been moved from jail to vacation in {guild}. there is no end date; your roles are still saved and come back when a moderator releases you.",
	},
	KeyVacationFromJailAnnounceForever: {
		register: RegisterPlayful,
		required: []string{"members"},
		maxLen:   maxMessageContent,
		fallback: "{members} has been moved from jail to vacation, until further notice.",
	},
	KeyVacationToJailForever: {
		register: RegisterPlain,
		required: []string{"guild"},
		maxLen:   maxEmbedDescription,
		fallback: "your vacation in {guild} is over early: you have been moved to jail with no end date. your roles are still saved and come back when a moderator releases you.",
	},
	KeyVacationToJailAnnounceForever: {
		register: RegisterPlayful,
		required: []string{"members"},
		maxLen:   maxMessageContent,
		fallback: "{members} has been moved from vacation to jail, until further notice.",
	},

	KeyDenied: {
		register: RegisterPlayful,
		maxLen:   maxMessageContent,
		fallback: "you are not allowed to run this command.",
	},
	KeyPluginDisabled: {
		register: RegisterPlayful,
		maxLen:   maxMessageContent,
		fallback: "that feature is switched off in this server.",
	},
	KeyGuildOnly: {
		register: RegisterPlayful,
		maxLen:   maxMessageContent,
		fallback: "that only works inside a server.",
	},
	KeyStaleComponent: {
		register: RegisterPlayful,
		maxLen:   maxMessageContent,
		fallback: "that button is not wired up any more.",
	},
	KeyBroken: {
		register: RegisterPlayful,
		maxLen:   maxMessageContent,
		fallback: "something went wrong handling that.",
	},
	KeyPing: {
		register: RegisterPlayful,
		maxLen:   maxMessageContent,
		fallback: "kik-ong!",
	},

	KeyFundingAsk: {
		register: RegisterPlayful,
		maxLen:   maxEmbedDescription,
		fallback: "this filter runs on donated credit. the jar is below.",
	},
	KeyContestAnnounce: {
		register: RegisterPlayful,
		// opens is Discord's own relative timestamp markup, the same choice
		// KeyJailNotice makes: each reader sees it counted down in their own
		// timezone, and it stays right when somebody scrolls back to it.
		required: []string{"title", "opens"},
		maxLen:   maxEmbedDescription,
		fallback: "contest time: {title}. submissions open {opens}.",
	},
	KeyContestSubmissionsOpen: {
		register: RegisterPlayful,
		required: []string{"title", "until"},
		maxLen:   maxEmbedDescription,
		fallback: "{title} is open for entries, closing {until}.",
	},
	KeyContestVotingOpen: {
		register: RegisterPlayful,
		required: []string{"title", "count", "until"},
		maxLen:   maxEmbedDescription,
		fallback: "voting is open on {title}. {count} entries, closing {until}.",
	},
	KeyContestWinner: {
		register: RegisterPlayful,
		required: []string{"winner", "votes"},
		maxLen:   maxEmbedDescription,
		fallback: "{winner} takes it with {votes} votes.",
	},
	KeyContestNoEntries: {
		register: RegisterPlayful,
		required: []string{"title"},
		maxLen:   maxEmbedDescription,
		fallback: "nobody entered {title}. it happens.",
	},
	KeyContestPrizePledged: {
		register: RegisterPlayful,
		required: []string{"donor", "prize"},
		maxLen:   maxEmbedDescription,
		fallback: "{donor} put up {prize}.",
	},
	KeyRecapQuiet: {
		register: RegisterPlayful,
		// No placeholders: the facts (window, counts, cost) are code's.
		maxLen:   maxEmbedDescription,
		fallback: "nothing much happened. a quiet one",
	},
	KeyRecapFresh: {
		register: RegisterPlayful,
		maxLen:   maxEmbedDescription,
		fallback: "there's a recap from a moment ago, so here's that one",
	},
	KeyRecapOff:           {register: RegisterPlayful, maxLen: maxEmbedDescription, fallback: "recaps are off in this server. an admin can turn them on at /recap settings"},
	KeyRecapWriting:       {register: RegisterPlayful, maxLen: maxEmbedDescription, fallback: "i'm already writing one. it'll be up in a minute"},
	KeyRecapNotHere:       {register: RegisterPlayful, maxLen: maxEmbedDescription, fallback: "i couldn't find this channel, so i can't tell who would read a recap here"},
	KeyRecapUnavailable:   {register: RegisterPlayful, maxLen: maxEmbedDescription, fallback: "there's no ai budget left for a recap today, or no key on /aimod settings"},
	KeyRecapFailed:        {register: RegisterPlayful, maxLen: maxEmbedDescription, fallback: "i couldn't write one just now. try again in a while"},
	KeyRecapOptedOut:      {register: RegisterPlayful, maxLen: maxEmbedDescription, fallback: "done. i'll leave your messages out of recaps from now on"},
	KeyRecapOptedIn:       {register: RegisterPlayful, maxLen: maxEmbedDescription, fallback: "you're back in. your messages can go into recaps again"},
	KeyRecapLimit:         {register: RegisterPlayful, maxLen: maxEmbedDescription, fallback: "you asked for one a little while ago. give it a bit before the next"},
	KeyRecapCantRead:      {register: RegisterPlayful, maxLen: maxEmbedDescription, fallback: "discord isn't sending me message content, so there's nothing i can recap"},
	KeyRecapThanks:        {register: RegisterPlayful, maxLen: maxEmbedDescription, fallback: "noted, thanks. it helps the next one"},
	KeyRecapNotVotable:    {register: RegisterPlayful, maxLen: maxEmbedDescription, fallback: "i can't take a vote on that one anymore. it's too old, or it isn't a recap"},
	KeyZipUnzipped:        {register: RegisterPlayful, maxLen: maxEmbedDescription, fallback: "you're out of the bag and your roles are back"},
	KeyZipNotZipped:       {register: RegisterPlayful, maxLen: maxEmbedDescription, fallback: "you're not in a bag i can open"},
	KeyZipNudge:           {register: RegisterPlayful, maxLen: maxEmbedDescription, fallback: "you're in the ziploc bag. type /unzip to get your roles back"},
	KeyZipStaffBag:        {register: RegisterPlayful, maxLen: maxEmbedDescription, fallback: "you're in the server's own bag, which staff closed. that one's theirs to open"},
	KeyZipBusy:            {register: RegisterPlayful, maxLen: maxEmbedDescription, fallback: "i'm already letting you out. give it a moment"},
	KeyZipOff:             {register: RegisterPlayful, maxLen: maxEmbedDescription, fallback: "there's no rezippening in this server"},
	KeyRoleMenuChanged:    {register: RegisterPlayful, maxLen: maxEmbedDescription, fallback: "done. here's what changed"},
	KeyRoleMenuUnchanged:  {register: RegisterPlayful, maxLen: maxEmbedDescription, fallback: "nothing to change: you already have that"},
	KeyRoleMenuRestricted: {register: RegisterPlain, maxLen: maxEmbedDescription, fallback: "your roles are on hold right now, so i can't change them. they come back as they were"},
	KeyRoleMenuRefused:    {register: RegisterPlayful, maxLen: maxEmbedDescription, fallback: "i can't hand that one out. an admin needs to look at this menu"},
	KeyRoleMenuSlow:       {register: RegisterPlayful, maxLen: maxEmbedDescription, fallback: "that's a lot of changes at once. give it a minute"},
	KeyRoleMenuCooldown: {
		register: RegisterPlayful,
		required: []string{"when"},
		maxLen:   maxEmbedDescription,
		fallback: "you switched not long ago. you can switch again {when}",
	},
	KeyRoleMenuNeeds: {
		register: RegisterPlayful,
		required: []string{"roles"},
		maxLen:   maxEmbedDescription,
		fallback: "that one needs {roles} first",
	},
	KeyRoleMenuWelcome: {
		register: RegisterPlayful,
		required: []string{"menu"},
		maxLen:   maxEmbedDescription,
		fallback: "welcome in. pick yours from {menu} whenever you're ready",
	},
	KeyRoleMenuFull: {
		register: RegisterPlayful,
		required: []string{"max"},
		maxLen:   maxEmbedDescription,
		fallback: "you can hold {max} from this menu. take one off first",
	},
	KeyZipCountdown: {
		register: RegisterPlayful,
		required: []string{"when"},
		maxLen:   maxEmbedDescription,
		fallback: "the next rezippening is {when}",
	},
	KeyContestTicker: {
		register: RegisterPlayful,
		// No placeholders at all, deliberately: this scrolls past in a
		// margin and carries no fact anybody acts on. Everything load
		// bearing on that page is a code-authored field beside it.
		maxLen:   maxMessageContent,
		fallback: "somebody made a thing. be nice about it",
	},
	KeyFundingThanks: {
		register: RegisterPlayful,
		required: []string{"raised"},
		maxLen:   maxEmbedDescription,
		fallback: "{raised} donated so far. thank you.",
	},
	// Plain, for the same reason moderation.* is: a server about to lose its
	// filter is not a playful moment. {runway} is required because how long
	// is left is the entire content of the warning, and a line that dropped
	// it would read as a vague grumble rather than a deadline.
	KeyFundingLow: {
		register: RegisterPlain,
		required: []string{"runway"},
		maxLen:   maxEmbedDescription,
		fallback: "about {runway} of scanning credit left.",
	},
	KeyFundingDry: {
		register: RegisterPlain,
		maxLen:   maxEmbedDescription,
		fallback: "the scanning credit has run out. only the built-in pattern checks are running.",
	},
}
