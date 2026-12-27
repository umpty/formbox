package spam

import (
	"slices"
	"strings"
)

// isReport finds a customer who says that something does not work for him. The table of words was learned from messages
// where nobody has customers, and takes accounts, passwords and orders for advertising.
func isReport(text string) bool {
	text = strings.ReplaceAll(text, "\u2019", "'")
	has := func(phrase string) bool { return contains(text, phrase) }

	return slices.ContainsFunc(matters(), has) && slices.ContainsFunc(troubles(), has)
}

// matters are what a customer has with a shop, folded.
func matters() []string {
	return []string{
		"login", "log in", "logging in", "sign in", "password", "my order", "order number",
		"inlog", "wachtwoord", "bestelling", "einlog", "anmelden", "anmeldung", "passwort", "bestellung",
		"me connecter", "connexion", "mot de passe", "commande", "iniciar sesion", "contrasena", "pedido",
		"accedere", "accesso", "ordine", "iniciar sessao", "palavra-passe", "senha", "encomenda",
		"zalogowa", "logowani", "haslo", "zamowieni", "войти", "парол", "заказ", "giri\u015f", "\u015fifre", "sipari\u015f",
	}
}

// troubles are what goes wrong with it.
func troubles() []string {
	return []string{
		"not work", "doesn't", "does not", "don't", "can't", "cannot", "can not", "fails", "failed", "error", "broken", "wrong", "not accepted", "locked", "not arrived", "not received",
		"werkt niet", "kan niet", "lukt niet", "foutmelding", "niet ontvangen", "niet aangekomen", "niet binnen",
		"funktioniert nicht", "kann mich nicht", "kann ich nicht", "geht nicht", "fehler", "nicht angekommen", "nicht erhalten",
		"ne marche pas", "ne fonctionne pas", "erreur", "pas recu", "pas arrive", "n'arrive pas", "ne peux pas",
		"no funciona", "no puedo", "no ha llegado", "no he recibido", "non funziona", "non riesco", "errore", "non e arrivat", "non ho ricevuto",
		"nao funciona", "nao consigo", "erro", "nao chegou", "nao recebi", "nie dziala", "nie moge", "blad", "nie dotar", "nie otrzymal",
		"не работает", "не могу", "ошибк", "не приш", "cal\u0131\u015fm\u0131yor", "yapam\u0131yorum", "hata", "gelmedi", "giremiyorum",
	}
}
