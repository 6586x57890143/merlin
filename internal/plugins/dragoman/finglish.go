package dragoman

import (
	"regexp"
	"strings"
)

// Persian in Latin letters (Finglish). Nobody agrees how to spell it, and its
// verbs and nouns carry their endings, so a list of words as typed misses
// most of it. A word is folded to how it sounds and then read as a word, a
// word with an ending, or a verb. All of it is by hand: what corpora there
// are were romanized by rule, one spelling a word.

// soundAlikes are the spellings of one sound, longest first where one starts
// another.
var soundAlikes = strings.NewReplacer("'", "", "x", "kh", "q", "gh", "ck", "k",
	"oo", "o", "ou", "o", "u", "o", "ee", "i", "iy", "i", "ey", "ei", "ay", "ai", "w", "v")

// fold is how a word in lowercase sounds, near enough: kheyli, kheili and
// xeyli are one word.
func fold(w string) string {
	w = soundAlikes.Replace(w)
	b := make([]byte, 0, len(w))
	for i := range len(w) {
		if i == 0 || w[i] != w[i-1] {
			b = append(b, w[i])
		}
	}
	w = string(b)
	if s, ok := strings.CutSuffix(w, "eh"); ok && len(s) > 1 {
		return s + "e" // hameh
	}
	if s, ok := strings.CutSuffix(w, "y"); ok && len(s) > 1 {
		return s + "i"
	}
	return w
}

func folded(lists ...string) map[string]bool {
	out := map[string]bool{}
	for _, l := range lists {
		for w := range strings.FieldsSeq(l) {
			out[fold(w)] = true
		}
	}
	return out
}

var (
	// persianWords stand as they are.
	persianWords = folded(`chera chetori chetor chetoe chetorin kheili mikham daram dari dare darim darin darand daran
		hastam hasti hast hastim hastin hastid hastand hastan nist nistam nisti nistim nistin nistan nabashi nabash nabashe
		bashe bash bashi basham bashim bashin bashan baraye barat baram barash vali chon inja injast onja oonjast
		emruz emrooz emshab dishab diruz dirooz farda pasfarda parsal emsal dige digeh aslan faghat hamun hamoon hamin hamintor
		hamchin chikar chekar koja kojaei kojayi kojast mamnun mamnoon mamnoonam merci khodafez khodahafez khoda azizam aziz
		dadash dadashi abji berim biya bia biyain boro berid berin begu bego begoo hichi hich hichki hichvaght
		chand vaghean vaghan dorost dorosteh mishe nemishe goft bood budam bud boodand nabood raft
		khodam khodet khodesh khodemun khodetun khodeshun shoma oona unha ishun ishoon inha hameh hamash hamishe hamdige
		behet behem behesh beheshun azam azash azat bahat baham bahash ghablan badan badesh kheir kheyr areh
		chie chiye chieh kie kieh kiye injuri injoori unjuri oonjoori cheghadr cheghad chegad enghadr inghadr enghad ounghadr
		eyval ayval damet damesh ghorbunet ghorboonet ghorbanat ghorbunt fadat nooshe nush joon junam joonam jigar
		bebakhshid bebakhsh mazerat motasefam motshakeram moteshakeram tashakor lotfan khahesh khaheshan
		sobh sobhet shab shabet bekheir zohr asr hafte sobhune nahar sham
		hanuz hanooz hala alaan felan zood zud dir shayad hatman albate albatte bayad nabayad mitune momkene
		yani chejuri chejoori kodum kodoom yeki yechi chizi chiz ye yeho
		khub khoob khubi khubam khoobam khubim khoshgel khoshhal narahat khaste khasteh khastam asabani divune divane divooneh
		ghashang zesht bozorg kuchik koochik sard dagh tond aroom arum bahal ajab ajib sakht sakhte rahat
		pesar dokhtar mard zan baba maman khahar baradar madar pedar amoo ameh khaleh bacheha bache bachehha refigh rafigh dust doost dustam
		khune khoone khaneh madrese daneshgah kar kare karet pool pul mashin khiaboon shahr keshvar donya zendegi
		ghaza chai abjo noon nun gosht berenj
		gorosne gorosname teshne teshname konam koni kone konim konin konid bokon bokonam bokonim bokhor bokhoram khab bidar mariz dard saram delam dele del ghalb eshgh asheghetam asheghe khafe khafesho
		goh gooh kiri koskesh kosskesh jende bishoor bishour bisharaf ahmagh olagh khar kooni pedarsag
		farsi irani iran tehrun tehroon inglisi baladi balad baladam tavalod tavalodet mobarak eide eyd norooz nowruz
		rasti raste rast dorugh doroogh moshkel moshkeli harf harfe bazi film ahang aks khabar khabara
		ke vaghti vaght vaghte bezar bezan begir bekhab pasho vasta vaysa sabr lahze lahzeh daghighe saat rooz ruz ruze
		ba az dar ta agar age magar mage hamcheniin hamchenin chonke baad ghabl bala paein payin birun biroon dakhel posht jelo
		yek bebin beshin bekhor bede bedeh bekon bebar biar biyar bepors benevis bekhoon bekhun beshno bekesh goosh guosh
		dobare dobareh ettefaghan movaghatan hadeaghal hadaghal dalil dalile ghadr khodavand masool sarzamin ensan safar donbal donbale ama ammaa
		kasi kesi adam adama mardom hame chiza in un un oon oun ino uno inam unam
		ghabul kamel baram balad nakon nakonid nagoo nago naro narin nazan naya bargasht bargard nazar fekr fekre
		dooset duset dustet dooseton tang tange mesle mesl mese bishtar kamtar behtar behtarin badtar avalin akharin akhe akhar akharesh
		yavash zendebad marg bar salam salaam dorood dorud`)

	// persianNouns take endings: mine, yours, the, -s, is, more.
	persianNouns = folded(`khab khar del dast dast pa sar cheshm ghalb madar pedar baradar khahar maman baba dadash
		dokhtar pesar bache doost rafigh khune khone khane kar karam harf ghaza khab hal hava tavalod esm chiz ketab goshi lebas pool mashin
		khiaban shahr donya zendegi eshgh ashegh azab dard mariz khaste gorosne teshne divune khosh khoshgel khoshhal narahat
		bidar asabani garm sard khub khoob ghashang zesht bozorg kuchik sakht rahat bahal ajib kamel moshkel soal javab fekr
		hamsar hamkar hamsaye mardom keshvar ghorban ghorbun jan joon ruz shab hafte sal mah daghighe dars emtehan moalem daneshgah
		otagh dar panjere miz sandali hamin doroogh aks ahang bazi barname khabar rah ja vaght nafar mehman khandan otobus ghalam
		ast ra vay kash pish digar digari aya agha khanom besyar hamishe faghat ya anha ishan ruye dige hanuz bad
		mokh sedat seda rang ab zamin aseman khorshid deraz`)

	nounEnding = regexp.MustCompile(`^(.{3,}?)(?:y?e?(?:am|at|et|ash|esh|emon|eton|eshon|amon|aton|ashon|im|id|in|an|and|st)|y?[ie]|o|ro|tar|tarin|a(?:m|t|sh|i|ye|ro|st)?|ha(?:m|t|sh|i|ye|ro|mon|ton|shon)?)$`)

	// Verbs, as folded. mi- and nemi- go before either stem, be- and na-
	// before the present one; the past stands alone.
	presentStems = `ko(?:n|sh)|kha?|khah|dan|tavan|shin|r|g|bin|zan|d|dah|don|ton|fahm|bar|ar|yar|iar|khor|khon|nevis|khab|shin|shnav|shnov|shnas|gir|gard|rs|res|pors|frest|ferest|` +
		`khand|khar|frosh|forosh|posh|oft|ya|ia|a|mon|bakhsh|bash|shekan|shkan|tars|paz|poz|saz|soz|raghs|kesh|sh|zar|gozar|andaz|ndaz|jang|charkh|shor|` +
		`bor|band|cheshm|kar|ro|rav|sho|shav|go|gi|deh|jam|pich|lang|larz|chasb|parast|azar`
	pastStems = `kard|danest|tavanest|raft|goft|did|shod|bod|khord|dad|zad|gereft|greft|omad|amad|yomad|neshast|shast|mond|khabid|khandid|khond|fahmid|resid|rasid|khast|` +
		`tonest|donest|tonst|donst|bord|avord|vord|oftad|gozasht|zasht|nevesht|porsid|shenid|kharid|forokht|frokht|sokht|poshid|dasht|shenakht|shnakht|` +
		`sakht|pokht|bast|shekast|bakht|andakht|ndakht|ferestad|frestad|raghsid|tarsid|keshid|kosht|gasht|gardond|bakhshid|jangid|paid`
	ending = `(?:am|i|e|ad|im|id|in|an|and|h)`
	clitic = `(?:am|et|at|esh|ash|emon|eton|eshon|shon|sh|m|t|o)?`

	persianVerb = regexp.MustCompile(`^(?:` +
		`ne?mi(?:` + presentStems + `)` + ending + clitic +
		`|ne?mi(?:` + pastStems + `)` + ending + `?` + clitic +
		`|mi(?:` + presentStems + `)` + ending + clitic +
		`|mi(?:` + pastStems + `)` + ending + `?` + clitic +
		`|(?:be|bi)(?:` + presentStems + `)` + ending + clitic +
		`|na(?:` + presentStems + `)` + ending + clitic +
		`|(?:na|ne|ni)?(?:` + pastStems + `)(?:` + ending + `|eh)?(?:am|i|im|in|id|an)?` + clitic +
		`|nemi[a-z]{3,}` +
		`)$`)

	// persianLoans are in English mouths too, or are another language's: no
	// evidence alone.
	persianLoans = folded(`salam salaam khoda iran irani farsi norooz nowruz tehran baba maman chai merci aziz khan jan joon bazi
		film dorood mobarak eid yani bash del mard sham madar hamin hich`)

	// persianInEnglish are Persian words spelled like English ones (I, you,
	// this, yes, then): beside Persian they are not English.
	persianInEnglish = set(`man to too in on are na bad be do ta ba as az an age agar dare dari hale hala ham mage pas key ki kie che chi ke
		shod dad did mast mad mash bar dam dar kam kar key khan chin begin began boro bud pool sag sang shah tan tang tar zan
		alan o va ya yek do se har hast no nah khob khub darin barf bale are bazi berim game ranked ok lol bro vali farsi iran koja hey
		mal male mane mine mire bede bego bezan sob sar sard raft ma ra ro ye miad miai sham shoma zood din del ab mobile online`)
)

// latinPersian goes to the model beside a message that reads as Persian. The
// words it names are the ones a model trips on: each is English as well.
const latinPersian = `

A hint, which may be wrong: the message looks like Persian written by ear in Latin letters. Nobody spells it one way: x or kh, q or gh, oo, ou or u, ee or i, a doubled letter or not, and spoken forms (khune for khane, mikham for mikhaham). Sound it out rather than look the spelling up. Short words that look English are most likely Persian: man is I, to is you, in is this, un or oon is that, are is yes, bad is then or bad, ham is too, key is when, ki is who. A spelling you have not seen is no reason for a low confidence where the sentence makes sense.`

// persian reports whether w, in lowercase and no English word, is Persian.
func persian(w string) bool {
	if len(w) < 3 {
		return false
	}
	f := fold(w)
	if persianWords[f] || persianNouns[f] || persianVerb.MatchString(f) {
		return true
	}
	m := nounEnding.FindStringSubmatch(f)
	return m != nil && (persianNouns[m[1]] || persianNouns[m[1]+"e"])
}
