package drm

import (
	"regexp"
	"strings"
)

// Category groups technologies by what they mean to a player.
type Category string

const (
	AntiTamper Category = "antitamper"
	Launcher   Category = "launcher"
	Online     Category = "online"
	Legacy     Category = "legacy"
	Account    Category = "account"
	SteamDRM   Category = "steam"
	OtherDRM   Category = "other"
	AntiCheat  Category = "anticheat"
)

// rank orders categories for the headline, most restrictive first.
var rank = map[Category]int{AntiTamper: 0, Online: 1, Legacy: 2, Launcher: 3, OtherDRM: 4, Account: 5, SteamDRM: 6, AntiCheat: 9}

// Tech is one recognised technology.
type Tech struct {
	ID   string   `json:"id"`
	Name string   `json:"name"`
	Cat  Category `json:"cat"`
}

type rule struct {
	re *regexp.Regexp
	Tech
}

func r(id, name string, cat Category, expr string) rule {
	return rule{regexp.MustCompile(`(?i)` + expr), Tech{id, name, cat}}
}

// Patterns are anchored on word boundaries on purpose. Plain substring tests
// find "origin" in "original", "tages" in "stages" and "fade" in "faded".
var drmRules = []rule{
	r("denuvo", "Denuvo Anti-Tamper", AntiTamper, `\bdenuvo\b`),
	r("vmprotect", "VMProtect", AntiTamper, `\bvm ?protect\b`),
	r("arxan", "Arxan Anti-Tamper", AntiTamper, `\barxan\b|\bguardit\b`),
	r("themida", "Themida", AntiTamper, `\bthemida\b|\bwinlicense\b`),
	r("enigma", "Enigma Protector", AntiTamper, `\benigma protect(or|ion)\b|^enigma$`),
	r("crackproof", "CrackProof", AntiTamper, `\bcrackproof\b`),
	// The bare word is a game character, so "DRM" has to follow.
	r("symbiote", "Symbiote DRM", OtherDRM, `\bsymbiote DRM\b`),
	r("capcom", "Capcom Anti-Tamper", AntiTamper, `\bcapcom anti-?\s?tamper\b`),
	r("aderow", "Aderow Anti-Tamper", AntiTamper, `\baderow\b`),

	r("online", "Always online", Online, `\balways[- ]?on(line)?\b|\b(constant|persistent|permanent|continuous) (internet|online)|requires? (an? )?(internet|online) connection at all times`),

	r("securom", "SecuROM", Legacy, `\bsecurom\b`),
	r("safedisc", "SafeDisc", Legacy, `\bsafe ?disc\b`),
	r("starforce", "StarForce", Legacy, `\bstar ?force\b`),
	r("tages", "TAGES", Legacy, `\btages\b`),
	r("solidshield", "SolidShield", Legacy, `\bsolid ?shield\b`),
	r("gfwl", "Games for Windows LIVE", Legacy, `\bgfwl\b|\bgames for windows\b`),
	r("byteshield", "ByteShield", Legacy, `\bbyteshield\b`),

	r("ea", "EA app", Launcher, `\bea (app|desktop|play|account|online)\b|\bea\.com\b|\borigin (client|account|app|online|software|overlay)\b|^origin$|\bea/origin\b`),
	r("ubisoft", "Ubisoft Connect", Launcher, `\bubi ?soft connect\b|\bu-?play\b|\bubisoft (account|game launcher)\b`),
	r("rockstar", "Rockstar Games Launcher", Launcher, `\brockstar (games)?\b|\bsocial club\b`),
	r("epic", "Epic Games account", Launcher, `\bepic (games?|online services|account)\b`),
	r("battlenet", "Battle.net", Launcher, `\bbattle\.?net\b`),
	r("bethesda", "Bethesda.net", Account, `\bbethesda(\.net)?\b`),
	r("xbox", "Xbox / Microsoft account", Account, `\bxbox\b|\bmicrosoft (account|store)\b`),
	r("psn", "PlayStation Network account", Account, `\bplaystation( network)?\b|\bpsn\b`),
	r("activision", "Activision account", Account, `\bactivision\b`),
	r("2k", "2K account", Account, `\b2k (account|launcher|games)\b`),
	r("squareenix", "Square Enix account", Account, `\bsquare enix\b`),
	r("activationlimit", "Activation limit", OtherDRM, `\b(machine|device|hardware|pc)s? (activation|install)|\bactivation limit\b|\bactivations? (per|a) day\b`),
}

var reDenuvoAC = regexp.MustCompile(`(?i)\bdenuvo\s+anti-?\s?cheat\b`)

// anti-cheat names arrive in many spellings; these fold them together.
var acRules = []rule{
	r("eac", "Easy Anti-Cheat", AntiCheat, `easy ?anti-?\s?cheat|\beac\b`),
	r("battleye", "BattlEye", AntiCheat, `battl?eye`),
	r("vac", "Valve Anti-Cheat", AntiCheat, `\bvac\b|valve anti-?\s?cheat`),
	r("ea-ac", "EA Javelin Anticheat", AntiCheat, `\bea (javelin )?anti-?\s?cheat|\bjavelin\b|eaanticheat`),
	r("ricochet", "RICOCHET", AntiCheat, `ricochet`),
	r("vanguard", "Riot Vanguard", AntiCheat, `\bvanguard\b`),
	r("denuvo-ac", "Denuvo Anti-Cheat", AntiCheat, `denuvo\s+anti-?\s?cheat`),
	r("gameguard", "nProtect GameGuard", AntiCheat, `game ?guard|nprotect`),
	r("xigncode", "XIGNCODE3", AntiCheat, `xigncode`),
	r("ace", "Anti-Cheat Expert", AntiCheat, `anti-?\s?cheat ?expert|\bace\b`),
	r("punkbuster", "PunkBuster", AntiCheat, `punkbuster`),
	r("equ8", "EQU8", AntiCheat, `\bequ8\b`),
	r("fairfight", "FairFight", AntiCheat, `fairfight`),
	r("faceit", "FACEIT", AntiCheat, `faceit`),
}

// Identify returns every DRM technology named in free text.
// Denuvo Anti-Cheat is a different product and is never read as Anti-Tamper.
func Identify(text string) []Tech {
	var out []Tech
	t := reDenuvoAC.ReplaceAllString(text, " ")
	for _, r := range drmRules {
		if r.re.MatchString(t) {
			out = append(out, r.Tech)
		}
	}
	return out
}

// IdentifyAC normalises one anti-cheat name, keeping unknown ones as they are.
func IdentifyAC(name string) Tech {
	name = strings.TrimSpace(name)
	for _, r := range acRules {
		if r.re.MatchString(name) {
			return r.Tech
		}
	}
	return Tech{"ac:" + strings.ToLower(name), name, AntiCheat}
}

func techByID(id string) Tech {
	for _, set := range [][]rule{drmRules, acRules} {
		for _, r := range set {
			if r.ID == id {
				return r.Tech
			}
		}
	}
	return Tech{ID: id, Name: id, Cat: OtherDRM}
}
