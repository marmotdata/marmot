package tablefacts

import (
	"regexp"
	"slices"
	"strings"

	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/sensitivity"
)

// closedParts are what a table about health, pay or staff matters has somewhere in its name, or in that of its schema or database. Nothing of such a table is read, whoever it is about.
var closedParts = strings.Fields(`patient prescription therap medical medicat clinic hospital diagnos disease illness allerg symptom health vaccin immunis immuniz dental dentist physio surger nurse counsel pregnan
	payroll payslip salar wages remunerat pension absence sicknote sickleave sickday misconduct disciplin grievance dismissal timesheet appraisal
	paciente receta salud medico nomina sueldo ausencia krank gehalt gehaelter lohn abwesenheit urlaub arztbesuch salaire maladie sante conge saude receita ferias personalakte`)

// closedWords are those that mean it only as a word of their own.
var closedWords = strings.Fields(`hr sick wage leave leaves staff personnel personal pay rota rotas roster rosters gp doctor doctors treatment treatments hiv addiction addictions illnesses diagnosis`)

// staffMatters close a table that also names employees.
var staffMatters = strings.Fields(`shift shifts schedule schedules attendance holiday holidays vacation vacations training trainings complaint complaints review reviews performance warning warnings termination terminations contract contracts benefit benefits bonus bonuses compensation time hours exit exits incident incidents evaluation evaluations`)

// peopleParts are what the names of the tables a business has about its customers, users and employees have in them, written without a break as well.
var (
	peopleParts    = strings.Fields(`customer kunde cliente client user usuario usuaria utilisateur benutzer nutzer member mitglied miembro membro membre contact contacto contato subscriber abonnent abonne suscriptor employee mitarbeiter empleado empregado funcionario employe tenant guest`)
	peopleWords    = strings.Fields(`cust usr mbr cont emp emps`)
	customerPrefix = regexp.MustCompile(`^cust(?:[^o]|$)`)
)

// aboutPeople reports whether a table is about customers, users, members, contacts or employees, of which only kinds are counted, and whether nothing of it may be read. Names decide, so one that is only taken for such a table loses some of its columns.
func aboutPeople(about *table) (people, closed bool) {
	names := slices.Concat([]string{about.Name}, about.parts)
	for _, name := range slices.Concat(names, []string{about.Schema, about.Database}) {
		words := sensitivity.Words(name)
		whole := strings.Join(words, "")
		if slices.ContainsFunc(closedParts, func(p string) bool { return strings.Contains(whole, p) }) || slices.ContainsFunc(words, func(w string) bool { return slices.Contains(closedWords, w) }) {
			return true, true
		}
	}
	for _, name := range names {
		words := sensitivity.Words(name)
		whole := strings.Join(words, "")
		is, only := sensitivity.Asset{Name: name}.AboutPeople()
		if is && only {
			return true, true
		}
		if strings.Contains(whole, "employee") && slices.ContainsFunc(words, func(w string) bool { return slices.Contains(staffMatters, w) }) {
			return true, true
		}
		people = people || is || slices.ContainsFunc(peopleParts, func(p string) bool { return strings.Contains(whole, p) }) ||
			slices.ContainsFunc(words, func(w string) bool { return slices.Contains(peopleWords, w) || customerPrefix.MatchString(w) })
	}
	return people, false
}

// peopleKinds are those of kinds that say nothing of a person's worth, home or work, which the rest may in a table about people: a grade, a size, a unit, a department, st for a street.
var peopleKinds = strings.Fields(`status state stage type kind category priority currency country region tier plan method mode language locale platform environment env role
	sts typ cat ccy curr
	estado tipo categoria divisa pais moneda statut etat categorie devise pays zustand kategorie waehrung situacao moeda`)

// commonWords are what a column of a table about people may be called beside its kind, and what the values kept of it are made of. A value with any other word may be a name, which nothing in it tells, so it is only counted among the others. None of these is a usual first name or says how a person lives.
var commonWords = strings.Fields(`
	a an and as at by for from in no not of off on or out per the to up via with yes
	order orders payment payments invoice billing bill bills subscription subscriptions sub subs membership memberships account accounts acct plan plans ticket tickets support job jobs task tasks quote quotes lead leads deal deals project projects campaign campaigns event events booking bookings appointment appointments visit visits session sessions request requests return returns refund refunds shipment shipments shipping delivery deliveries fulfilment fulfillment product products item items service services device devices property license licence licenses log logs message messages notification notifications email phone sms push chat call calls post web website online offline app mobile desktop tablet laptop server browser api import export sync file document report form survey feedback review reviews rating content page link campaign
	customer user member contact employee client tenant guest subscriber company business organisation organization org team teams group partner reseller supplier suppliers vendor wholesaler wholesale retailer retail distributor manufacturer agency enterprise corporate private public personal individual consumer household b2b b2c smb sme
	status state stage phase type kind category priority currency country region tier level mode method language locale platform environment role code last first current previous next old new main default other others unknown none na null general misc various custom standard normal regular common basic advanced
	open opened closed close pending waiting awaiting wait hold held paused pause active inactive activated deactivated enabled disabled live draft drafts scheduled planned confirmed unconfirmed booked rebooked cancelled canceled cancel cancellation expired expiring lapsed renewed renewal renew ended finished finish done complete completed incomplete partial partially full fully started start starting begun running run stopped stop queued ready processing processed process progress working workshop
	new created create received receive accepted accept approved approve approval declined decline denied rejected reject reviewed submitted submit sent send resent delivered dispatched shipped ship packed picked picking collected collection returned lost found won missed noshow show failed failure fail error errors success successful succeeded timeout retry retrying valid invalid verified unverified verification validated registered unregistered invited invitation joined signed signup login logout churned churn onboarding onboarded converted qualified unqualified contacted nurture negotiation proposal prospect opportunity cold warm hot
	paid unpaid due overdue outstanding settled charged charge refunded void voided billed unbilled free paying prepaid postpaid trial trialing trialling cash cards cheque check transfer wire direct debit invoice online paypal stripe visa mastercard amex sepa ach voucher coupon gift
	blocked unblocked banned suspended locked unlocked deleted removed archived hidden visible published unpublished subscribed unsubscribed bounced muted flagged spam merged duplicate assigned unassigned escalated resolved unresolved solved unsolved reopened reopen triaged backlog todo doing progress transit stock backordered backorder replaced replacement repaired repair fixed fix broken use used unused spare retired
	low medium high highest lowest urgent critical blocker minor normal rush express standard economy
	free starter lite light plus pro professional premium premier business enterprise unlimited limited growth scale essential essentials startup hobby bronze silver gold platinum diamond vip bundle addon pack package class classes pass passes
	hourly daily weekly biweekly fortnightly monthly quarterly annual annually yearly year years month months week weeks day days hour hours once recurring rolling fixed term one two three four five six multi
	admin administrator superadmin viewer editor author publisher moderator operator developer readonly read write manager agent guest bot system automated automatic auto manual manually internal external
	question questions problem problems incident incidents bug bugs feature issue issues complaint enquiry inquiry change upgrade upgraded downgrade downgraded installation install maintenance inspection consultation training demo trial setup
	purchase sale sales rental rent lease quote deposit subscription donation fee fees tax discount promo promotion referral referred organic social search ads paid newsletter
	flat house apartment studio office shop store warehouse garage garden kitchen bathroom boiler heating plumbing electrical roof
	junior senior adult associate honorary species dog cat rabbit bird horse
	mot tyres brakes exhaust colour cut nails
	insured uninsured insurance
	north south east west central emea apac latam amer eu uk us usa row dach nordics benelux europe asia africa oceania global domestic international national local
	germany spain italy portugal netherlands belgium switzerland austria sweden norway denmark finland poland ireland greece hungary romania canada mexico brazil argentina japan china singapore australia united kingdom states zealand
	english german french spanish italian portuguese dutch swedish danish polish japanese chinese korean arabic
	ios android windows macos linux chrome firefox safari edge google apple microsoft facebook github sso saml oauth password
	production staging development test testing dev prod sandbox
	activo activa inactivo inactiva pendiente pagado pagada enviado enviada entregado entregada cancelado cancelada abierto abierta cerrado cerrada baja alta nuevo nueva mensual anual vencido completado
	aktiv inaktiv offen erledigt bezahlt unbezahlt versendet geliefert storniert gekuendigt neu geschlossen abgeschlossen bestaetigt monatlich jaehrlich
	actif inactif actifs paye payee impaye envoye livre annule annulee ouvert ferme resilie termine mensuel annuel nouveau attente
	ativo inativo pago pendente enviado entregue aberto fechado concluido
	add walk sign fit
	opn shp cls can cxl act ina`)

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
func commonOnly(text string, more ...string) bool {
	words := sensitivity.Words(text)
	return !slices.ContainsFunc(words, func(w string) bool {
		return !common[w] && !slices.Contains(more, w) && strings.Trim(w, "0123456789") != ""
	})
}

// kindOfPeople reports whether a column of a table about people names a kind that may be counted.
func kindOfPeople(c asset.SchemaColumn) bool {
	rank, ok := categoryRank(c)
	return ok && rank < len(kinds) && slices.Contains(peopleKinds, kinds[rank]) && commonOnly(c.Name, slices.Concat(kinds, suffixes)...)
}

// commonValues leaves of the values of a column of a table about people those that can be no name.
func commonValues(c asset.SchemaColumn, groups []Value) []Value {
	rank, _ := categoryRank(c)
	place := rank >= 0 && rank < len(kinds) && slices.Contains(strings.Fields(`currency country language locale divisa pais moneda devise pays waehrung moeda ccy curr`), kinds[rank])
	return slices.DeleteFunc(slices.Clone(groups), func(v Value) bool {
		return !v.Number && !commonOnly(v.Value) && (!place || !placeCode.MatchString(v.Value))
	})
}
