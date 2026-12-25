package tablefacts

import (
	"regexp"
	"slices"
	"strings"

	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/sensitivity"
)

// closedStarts begin a word in the name of a table about health, pay, staff matters or people of other kinds than customers, or in that of its schema or database. Nothing of such a table is read.
var closedStarts = strings.Fields(`staff sickness gpappoint patient prescri therap medical medicat medici medico medica medecin clinic klinik hospital diagnos disease illness allerg symptom vaccin immunis immuniz dental dentist zahnarzt physio chiropract osteopath podiatr psycholog psychiatr optician optom orthop surger nurse midwi ambulanc injur wound rehab counsel pregnan matern patern bereave wellbeing praxis behandlung kranken krankm paciente consulta maladie sante arztbesuch arzttermin
	payroll payslip salar wages remunerat pension overtime redundanc absence sicknote sickleave sickday misconduct disciplinar disziplinar grievance dismissal timesheet recruit nomina sueldo ausencia gehalt gehaelter abwesenheit urlaub arbeitszeit salaire personalakte
	student pupil schueler alumno estudiante etudiant aluno candidat applicant inmate prisoner volunteer donor claimant passenger refugee`)

// closedParts are those long enough to mean it anywhere in a word, since a name may be written without a break.
var closedParts = strings.Fields(`patient health medical prescription payroll payslip timesheet grievance absence sicknote sickleave salar misconduct disciplinar dismissal gehalt`)

// closedWords are those that mean it only as a word of their own.
var closedWords = strings.Fields(`hr sick wage pay personnel rota rotas gp doctor doctors treatment treatments hiv addiction addictions blood mental care carers lohn lohnabrechnung conge conges saude salud ferias child children kinder ninos enfants`)

// openWords begin as those of closedStarts do and mean something else, machines beside "health" say that it is theirs and payWays beside "pay" that it is what customers do.
var (
	openWords = strings.Fields(`hospitality diagnostic diagnostics nursery nurseries consultation consultations consultant consultants consultancy medicion mediciones`)
	payWays   = strings.Fields(`method methods apple google samsung link links gateway gateways provider providers by per customer customers`)
	machines  = strings.Fields(`server servers service services system systems device devices network node nodes cluster clusters api host hosts software vehicle vehicles`)
)

// staffMatters close a table that also names employees, and the pairs one that names both.
var (
	staffWords   = strings.Fields(`employee employees worker workers emp emps mitarbeiter empleado empleados employe employes`)
	staffMatters = strings.Fields(`pay roster rosters appraisal appraisals shift shifts schedule schedules attendance holiday holidays vacation vacations training trainings complaint complaints review reviews performance warning warnings termination terminations contract contracts benefit benefits bonus bonuses compensation time hours exit exits incident incidents evaluation evaluations claim claims`)
	closedPairs  = [][2]string{{"performance", "reviews"}, {"performance", "review"}, {"bonus", "payments"}, {"bonus", "payment"}, {"job", "applications"}, {"job", "application"}, {"commission", "payouts"}, {"expense", "claims"}}
)

// peopleParts are what the names of the tables a business has about its customers, users and employees have in them, written without a break as well.
var (
	peopleParts    = strings.Fields(`customer kunde cliente client user usuario usuaria utilisateur benutzer nutzer member mitglied miembro membro membre contact contacto contato subscriber abonnent abonne suscriptor employee mitarbeiter empleado empregado funcionario employe tenant guest`)
	peopleWords    = strings.Fields(`cust usr mbr cont emp emps`)
	customerPrefix = regexp.MustCompile(`^cust(?:[^ao]|$|a[^r]|o[^dmrs]|orders?|ordr)`)
	falseFriends   = regexp.MustCompile(`^(?:sekunde|contactless|contactors?$)`)
)

// aboutPeople reports whether a table is about customers, users, members, contacts or employees, of which only kinds are counted, and whether nothing of it may be read. Names decide, so one that is only taken for such a table loses some of its columns.
func aboutPeople(about *table) (people, closed bool) {
	if about.IsNotPeople() {
		return false, false
	}
	names := slices.Concat([]string{about.Name}, about.parts)
	for _, name := range slices.Concat(names, []string{about.Schema, about.Database}) {
		words := sensitivity.Words(name)
		has := func(list []string) bool {
			return slices.ContainsFunc(words, func(w string) bool { return slices.Contains(list, w) })
		}
		held := slices.ContainsFunc(words, func(w string) bool {
			switch {
			case slices.Contains(openWords, w), strings.HasSuffix(w, "health") && has(machines), w == "pay" && has(payWays):
				return false
			case w == "care" && slices.Contains(words, "customer"):
				// A help desk
				return false
			}
			return slices.Contains(closedWords, w) || slices.ContainsFunc(closedStarts, func(p string) bool { return strings.HasPrefix(w, p) }) || slices.ContainsFunc(closedParts, func(p string) bool { return strings.Contains(w, p) })
		})
		pair := slices.ContainsFunc(closedPairs, func(p [2]string) bool { return slices.Contains(words, p[0]) && slices.Contains(words, p[1]) })
		if held || pair || has(staffWords) && has(staffMatters) {
			return true, true
		}
	}
	for _, name := range names {
		words := sensitivity.Words(name)
		is, only := sensitivity.Asset{Name: name}.AboutPeople()
		if is && only {
			return true, true
		}
		people = people || is || slices.ContainsFunc(words, func(w string) bool {
			return slices.Contains(peopleWords, w) || customerPrefix.MatchString(w) ||
				!falseFriends.MatchString(w) && slices.ContainsFunc(peopleParts, func(p string) bool { return strings.Contains(w, p) })
		})
	}
	return people || about.HoldsPeople(), false
}

// peopleKinds are those of kinds that say nothing of a person's worth, home or work, which the rest may in a table about people: a grade, a size, a unit, a department, st for a street.
var peopleKinds = strings.Fields(`status state stage type kind category priority currency country region tier plan method mode language locale platform environment env role
	sts typ cat ccy curr
	estado tipo categoria divisa pais moneda statut etat categorie devise pays zustand kategorie waehrung situacao moeda`)

// commonWords are what the values kept of a table about people are made of. A value with any other word may be a name, which nothing in it tells, so it is only counted among the others. None of these is a first name in a language Marmot has words of, or says how a person lives.
var commonWords = strings.Fields(`
	and by for from in no not of off on or out the to up via with yes
	order orders payment payments invoice billing bills subscription subscriptions sub subs membership memberships account accounts acct plan plans ticket tickets support job jobs task tasks quote quotes lead leads deal deals project projects campaign campaigns event events booking bookings appointment appointments visit visits session sessions request requests return returns refund refunds shipment shipments shipping delivery deliveries fulfilment fulfillment product products item items service services device devices property license licence licenses log logs message messages notification notifications email phone sms push chat call calls post web website online offline app mobile desktop tablet laptop server browser api import export sync file document report form survey feedback review reviews rating content link
	customer user member contact employee client tenant subscriber company business organisation organization team teams group partner reseller supplier suppliers vendor wholesaler wholesale retailer retail distributor manufacturer agency enterprise corporate private public consumer b2b b2c smb sme
	status state stage phase type kind category priority currency country region tier level mode method language locale platform environment role code last first current previous next old new main default other others unknown none na null general misc various custom standard normal regular common basic advanced
	open opened closed close pending waiting awaiting wait hold held paused pause active inactive activated deactivated enabled draft drafts scheduled planned confirmed unconfirmed booked rebooked cancelled canceled cancel cancellation expired expiring lapsed renewed renewal renew ended finished finish done complete completed incomplete partial partially full fully started start starting begun running run stopped stop queued ready processing processed process progress working workshop
	created create received receive accepted accept approved approve approval declined decline denied rejected reject reviewed submitted submit sent send resent delivered dispatched shipped ship packed picked picking collected collection returned lost found won missed noshow show failed failure fail error errors success successful succeeded timeout retry retrying valid invalid verified unverified verification validated registered unregistered invited invitation joined signed signup login logout churned churn onboarding onboarded converted qualified unqualified contacted nurture negotiation proposal prospect opportunity cold warm hot
	paid unpaid due overdue outstanding settled charged charge refunded void voided billed unbilled free paying prepaid postpaid trial trialing trialling cash cards cheque check transfer wire direct debit paypal stripe mastercard amex sepa voucher coupon gift
	blocked unblocked banned suspended locked unlocked deleted removed archived hidden visible published unpublished subscribed unsubscribed bounced muted flagged spam merged duplicate assigned unassigned escalated resolved unresolved solved unsolved reopened reopen triaged backlog todo doing transit stock backordered backorder replaced replacement repaired repair fixed fix broken use used unused spare retired
	low medium high highest lowest urgent critical blocker minor express economy
	starter lite light plus pro professional premium premier unlimited limited growth scale essential essentials startup hobby bronze silver gold platinum vip bundle addon pack package class classes pass passes
	hourly daily weekly biweekly fortnightly monthly quarterly annual annually yearly year years month months week weeks day days hour hours once recurring rolling term one two three four five six multi
	admin administrator superadmin viewer editor author publisher moderator operator developer readonly read write manager bot system automated automatic auto manual manually internal external
	question questions problem problems incident incidents bug bugs feature issue issues complaint enquiry inquiry change upgrade upgraded downgrade downgraded installation install maintenance inspection consultation training demo setup
	purchase sale sales rental deposit donation fee fees tax discount promo promotion referral referred organic social search ads newsletter
	flat house apartment studio office shop store warehouse garage garden kitchen bathroom boiler heating plumbing electrical roof
	junior senior associate honorary species dog rabbit bird horse
	mot tyres brakes exhaust colour cut nails
	insured uninsured insurance
	north south east central emea apac latam eu uk us usa row dach nordics benelux europe africa oceania global domestic international national local
	germany spain italy portugal netherlands belgium switzerland austria sweden norway denmark finland poland ireland greece hungary romania canada mexico brazil argentina japan singapore australia united kingdom states zealand
	english german french spanish italian portuguese dutch swedish danish polish japanese chinese korean arabic
	ios android windows macos linux chrome firefox safari edge google apple microsoft facebook github sso saml oauth password
	production staging development test testing prod sandbox
	activo activa inactivo inactiva pendiente pagado pagada enviado enviada entregado entregada cancelado cancelada abierto abierta cerrado cerrada baja nuevo nueva mensual anual vencido completado
	aktiv inaktiv offen erledigt bezahlt unbezahlt versendet geliefert storniert gekuendigt neu geschlossen abgeschlossen bestaetigt monatlich jaehrlich
	actif inactif actifs paye payee impaye envoye livre annule annulee ouvert ferme resilie termine mensuel annuel nouveau attente
	ativo inativo pago pendente entregue aberto fechado concluido
	add walk sign fit
	opn shp cls cxl
	ordered attended unattended filed arranged offered checked parts courier exchange pick pickup dropoff static dynamic voluntary involuntary negotiating negotiated technical strategic dark double twin mixed present notice given
	requested purchased reserved unreserved borrowed loaned issued reissued allocated unallocated installed uninstalled fitted unfitted washed washing cleaned cleaning serviced servicing inspected tested printed quoted invoiced credited debited transferred moved moving stored storing loaded unloaded dropped stitched assembled built building designed designing measured prepared preparing cooked cooking baked reconciled audited imported exported synced syncing connected disconnected connecting linked unlinked matched unmatched mapped upgradeable renewable refundable shared owned leased hired hiring trialled redeemed unredeemed refused withdrawn revoked granted extended shortened delayed postponed late unscheduled overbooked waitlisted waitlist preordered preorder opted opt sampled
	good bad fair poor excellent average positive negative neutral stable unstable smart simple complex small large extra tiny huge wide narrow heavy soft hard indoor outdoor remote onsite offsite physical digital virtual hybrid electric electronic wireless wired portable permanent temporary seasonal occasional frequent rare casual formal official unofficial primary secondary tertiary final initial interim original copy backup
	morning afternoon evening night weekend weekday lunch dinner breakfast
	box boxes parcel pallet letter envelope bag bottle keg case crate container bulk set kit piece unit
	car van truck motorcycle scooter bicycle bike boat yacht caravan trailer bus train plane
	paper plastic metal wooden wool leather
	watch camera printer router monitor headset keyboard mouse terminal reader sensor meter
	course lesson lessons workshops seminar webinar tour trip hire hosting consulting
	corporation vat bookkeeping advisory planning`)

var common = func() map[string]bool {
	out := map[string]bool{}
	for _, w := range commonWords {
		out[w] = true
	}
	return out
}()

// placeCode is a currency, a country or a language in a code of its own.
var placeCode = regexp.MustCompile(`^(?:[A-Z]{2,3}|[a-z]{2}|[a-z]{2}[-_][A-Za-z]{2})$`)

// commonOnly reports whether words, or numbers beside them, are all common ones.
func commonOnly(text string) bool {
	return !slices.ContainsFunc(sensitivity.Words(text), func(w string) bool {
		return !common[w] && strings.Trim(w, "0123456789") != ""
	})
}

// ofOnePerson are words in a column's name that make its kind one of a person's own, or of the person who deals with them.
var ofOnePerson = strings.Fields(`relationship bereavement orientation citizen citizenship nationality housing household employment benefit benefits debt debts bankruptcy insolvency arrears credit income allergy allergen skin hair body diet dietary vulnerability vulnerable dependant dependants dependent dependents blacklist penalty penalties needs risk behaviour behavior conduct
	work working occupation driving mobility background tenancy hardship social
	agent agents artist artists barber stylist teacher tutor trainer coach instructor therapist mechanic owner seller keeper worker handled handler staff doctor nurse nickname name nick id driver assistant rep reps by who whom familiar familia civil`)

// kindOfPeople reports whether a column of a table about people names a kind that may be counted.
func kindOfPeople(c asset.SchemaColumn) bool {
	rank, ok := categoryRank(c)
	return ok && slices.Contains(peopleKinds, kinds[rank]) && !slices.ContainsFunc(sensitivity.Words(c.Name), func(w string) bool {
		return slices.Contains(ofOnePerson, w)
	})
}

// commonValues leaves of the values of a column of a table about people those that can be no name.
func commonValues(c asset.SchemaColumn, groups []Value) []Value {
	rank, _ := categoryRank(c)
	place := rank >= 0 && slices.Contains(strings.Fields(`currency country language locale divisa pais moneda devise pays waehrung moeda ccy curr`), kinds[rank])
	return slices.DeleteFunc(slices.Clone(groups), func(v Value) bool {
		return !v.Number && !commonOnly(v.Value) && (!place || !placeCode.MatchString(v.Value))
	})
}

// neverTold begin the words of values that say of someone what nobody but them should, whatever the table is called: violence, self harm, addiction, disease, pregnancy, sexual matters, religion, origin, party and asylum. Those a shop, a game or a factory has too are left out, such as theft, assault, black and labour.
var neverTold = regexp.MustCompile(` (?:burglar|einbruch|robber|homicid|manslaughter|rape |rapist|vergewaltig|stalking|violen|gewalt|abus|missbrauch|misshandl|maltrat|criminal|kriminell|convict|eating disorder|self harm|suicid|selbstmord|selbstverletz|overdose|anorex|bulimi` +
	`|addict|adicc|toxicoman|suechtig|alcoholi|alkoholi|heroin |cocaine|hiv |chlamydi|syphilis|sifilis|gonorrh|hepatitis|tubercul|cancer |diabet|epilep|dementia|demenz|schizo|depression|depresion|psychosis|covid` +
	`|pregnan|schwanger|enceinte|embaraz|gravidez|gestante|abortion|abortus|aborto|abtreibung|avortement|miscarr|fehlgeburt|ivf |sexual|sexuell|sexuel|gay |lesbi|bisex|homosex|heterosex|transgender` +
	`|muslim|moslem|musulman|christian |jewish|juedisch|judio|juif|hindu |catholic|catolic|catholique|katholisch|protestant|evangelisch|sikh |buddhis|atheis|caucasian|hispanic|gypsy|romani ` +
	`|tory |republican |democrat |socialist |communist |cdu |csu |spd |afd |asylum|asyl|refugee|refugiad|refugie|fluechtling|immigra|deport|overstay)`)

var (
	// testResult is what a test says, and tests are the words of a table or a column that make it one of a person's health.
	testResult = regexp.MustCompile(`^ (?:positi[vf][eoa]?|negati[vf][eoa]?) $`)
	tests      = regexp.MustCompile(` (?:tests?|lab|labs|laboratory|labor|sample|swab|screening|blood|virus|covid|hiv|health|medical|patients?|diagnos[a-z]*|clinic[a-z]*|disease|infections?) `)
)

// tellable leaves of the values of a column those that may be told, whatever the table is about.
func tellable(about *table, column string, values []Value) []Value {
	text := func(s string) string { return " " + strings.Join(sensitivity.Words(s), " ") + " " }
	ofHealth := tests.MatchString(text(about.Name)) || tests.MatchString(text(column))
	return slices.DeleteFunc(slices.Clone(values), func(v Value) bool {
		said := text(v.Value)
		return !v.Number && (neverTold.MatchString(said) || ofHealth && testResult.MatchString(said))
	})
}
