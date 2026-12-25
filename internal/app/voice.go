package app

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/lib/pq"
)

// ביטי's voice. The admin makes the clips once with Google Cloud Text-to-Speech (the server's own
// Cloud Run identity, no key needed), they are kept in biti_voice, and the app plays a random clip
// that fits the listener: a self-introduction on the site, a guest or a registered greeting in the
// app (each one says how many questions are left), and a short line when the day's questions run out.
// Every clip introduces her differently, says "אני ביטי, מבוססת Claude", and ends with one of the slogans.

type bitiLine struct{ ID, Kind, Text string }

// Full niqqud, so the voice reads every word the way it should be said.
var bitiLines = []bitiLine{
	{"intro1", "intro", "הַיי! אֲנִי בִּיטִי, מְבֻסֶּסֶת קְלוֹד, הַמַּדְרִיכָה שֶׁל בִּי טוּ מִי. אֲנִי כָּאן כְּדֵי לְהַסְבִּיר כָּל חֹק, כָּל נוֹשֵׂא וְכָל הַצְבָּעָה, בְּשָׂפָה פְּשׁוּטָה. כִּי בַּסּוֹף, אֲנַחְנוּ הַכֹּחַ."},
	{"intro2", "intro", "שָׁלוֹם, נָעִים מְאוֹד, אֲנִי בִּיטִי, מְבֻסֶּסֶת קְלוֹד. אֲנִי עוֹזֶרֶת לָכֶם לְהָבִין מָה קוֹרֶה בַּכְּנֶסֶת, בָּעִיר וּבַשְּׁכוּנָה, בְּלִי צַד וּבְלִי פּוֹלִיטִיקָה. וְתִזְכְּרוּ, אֲנַחְנוּ הָרִבּוֹן."},
	{"intro3", "intro", "מָה נִשְׁמָע? כָּאן בִּיטִי, מְבֻסֶּסֶת קְלוֹד, הָעוֹזֶרֶת הָאִישִׁית שֶׁלָּכֶם בְּבִּי טוּ מִי. אֲנִי עוֹזֶרֶת לְנַסֵּחַ הַצָּעוֹת, לִפְתֹּחַ נוֹשְׂאִים וּלְהָבִין כָּל הַחְלָטָה. כֹּחֵנוּ בְּאַחְדוּתֵנוּ."},
	{"intro4", "intro", "הַיי, אֲנִי בִּיטִי, מְבֻסֶּסֶת קְלוֹד! שׁוֹאֲלִים אוֹתִי, וַאֲנִי מַסְבִּירָה בְּקִצּוּר, בַּנְּעִימוּת, וּבְלִי לְהַבִּיעַ עֶמְדָּה. הַכֹּחַ בַּיָּדַיִם שֶׁלָּנוּ."},
	{"intro5", "intro", "בְּרוּכִים הַבָּאִים לְבִּי טוּ מִי! אֲנִי בִּיטִי, מְבֻסֶּסֶת קְלוֹד. כָּאן כָּל אֶחָד יָכוֹל לְהַשְׁפִּיעַ עַל מָה שֶׁקּוֹרֶה לְיַד הַבַּיִת, וַאֲנִי אֲלַוֶּה אֶתְכֶם בְּכָל צַעַד. אֲנַחְנוּ הוֹלְכִים לַעֲשׂוֹת שִׁנּוּי לְטוֹבָה."},

	{"guest1", "guest", "הַיי, אֲנִי בִּיטִי, מְבֻסֶּסֶת קְלוֹד. בְּתוֹר אוֹרְחִים, אֶפְשָׁר לִשְׁאֹל אוֹתִי עַד שְׁתֵּי שְׁאֵלוֹת אוֹ בַּקָּשׁוֹת בַּיּוֹם. רוֹצִים לְהַמְשִׁיךְ לְדַבֵּר אִתִּי? מִתְחַבְּרִים בְּחִנָּם, וּמְקַבְּלִים שֶׁבַע שְׁאֵלוֹת בַּיּוֹם. אֲנַחְנוּ הַכֹּחַ!"},
	{"guest2", "guest", "שָׁלוֹם! כָּאן בִּיטִי, מְבֻסֶּסֶת קְלוֹד, הַמַּדְרִיכָה שֶׁל בִּי טוּ מִי. שִׂימוּ לֵב, בְּלִי חִבּוּר יֵשׁ לָכֶם שְׁתֵּי שְׁאֵלוֹת אוֹ בַּקָּשׁוֹת בַּיּוֹם. כְּדַאי לְהִתְחַבֵּר, זֶה לוֹקֵחַ דַּקָּה, וְאָז נוּכַל לְהַמְשִׁיךְ לְשׂוֹחֵחַ. כֹּחֵנוּ בְּאַחְדוּתֵנוּ."},
	{"guest3", "guest", "נָעִים לְהַכִּיר, אֲנִי בִּיטִי, מְבֻסֶּסֶת קְלוֹד. עַכְשָׁו אַתֶּם בְּמַצַּב אוֹרֵחַ, עִם עַד שְׁתֵּי שְׁאֵלוֹת אוֹ בַּקָּשׁוֹת בַּיּוֹם. אֲנִי מַמְלִיצָה לְהִתְחַבֵּר, כְּדֵי שֶׁנּוּכַל לְהַמְשִׁיךְ. הַכֹּחַ בַּיָּדַיִם שֶׁלָּנוּ."},

	{"free1", "free", "הַיי, טוֹב שֶׁחֲזַרְתֶּם! אֲנִי בִּיטִי, מְבֻסֶּסֶת קְלוֹד. בְּתוֹר מִשְׁתַּמְּשִׁים רְשׁוּמִים, יֵשׁ לָכֶם עַד שֶׁבַע שְׁאֵלוֹת אוֹ בַּקָּשׁוֹת בַּיּוֹם. אָז עַל מָה נְדַבֵּר הַיּוֹם? אֲנַחְנוּ הָרִבּוֹן."},
	{"free2", "free", "שָׁלוֹם, כָּאן בִּיטִי, מְבֻסֶּסֶת קְלוֹד. אַתֶּם מְחֻבָּרִים, וְיֵשׁ לָכֶם עַד שֶׁבַע שְׁאֵלוֹת וּבַקָּשׁוֹת בְּכָל יוֹם. אֲנִי כָּאן כְּדֵי לְהַסְבִּיר, לַעֲזֹר לְנַסֵּחַ, וּלְכַוֵּן. אֲנַחְנוּ הוֹלְכִים לַעֲשׂוֹת שִׁנּוּי לְטוֹבָה."},
	{"free3", "free", "הַיי, אֲנִי בִּיטִי, מְבֻסֶּסֶת קְלוֹד, וּשְׂמֵחָה לַעֲזֹר! הַיּוֹם מְחַכּוֹת לָכֶם עַד שֶׁבַע שְׁאֵלוֹת אוֹ בַּקָּשׁוֹת. שׁוֹאֲלִים, וַאֲנִי עוֹנָה בְּפַשְׁטוּת וּבְלִי צַד. אֲנַחְנוּ הַכֹּחַ."},

	{"glimit1", "guest_limit", "הַשְּׁאֵלוֹת שֶׁל הַיּוֹם נִגְמְרוּ. אֲבָל אַל דְּאָגָה, מִתְחַבְּרִים בְּחִנָּם, וּמְקַבְּלִים שֶׁבַע שְׁאֵלוֹת בַּיּוֹם. אֲנִי מְחַכָּה לָכֶם!"},
	{"glimit2", "guest_limit", "זֶהוּ לְהַיּוֹם בְּמַצַּב אוֹרֵחַ. אִם תִּתְחַבְּרוּ, נוּכַל לְהַמְשִׁיךְ לְדַבֵּר כְּבָר עַכְשָׁו. הַכֹּחַ בַּיָּדַיִם שֶׁלָּנוּ."},

	{"flimit1", "free_limit", "סִיַּמְתֶּם אֶת שֶׁבַע הַשְּׁאֵלוֹת שֶׁל הַיּוֹם. רוֹצִים לְהַמְשִׁיךְ? יֵשׁ מָנוּי בִּי טוּ מִי פְּרוֹ, בְּאַרְבָּעִים וְתִשְׁעָה שְׁקָלִים לְחֹדֶשׁ. וְאֶפְשָׁר גַּם פָּשׁוּט לַחֲזֹר מָחָר."},
	{"flimit2", "free_limit", "הַשְּׁאֵלוֹת הַחִנָּמִיּוֹת לְהַיּוֹם נִגְמְרוּ. עִם מָנוּי פְּרוֹ, בְּאַרְבָּעִים וְתִשְׁעָה שְׁקָלִים לְחֹדֶשׁ, אֶפְשָׁר לְהַמְשִׁיךְ לְשׂוֹחֵחַ אִתִּי הַרְבֵּה יוֹתֵר. נִתְרָאֶה!"},
}

var ttsClient = &http.Client{Timeout: 30 * time.Second}

// gcpToken asks the Cloud Run metadata server for an access token of the service's identity.
func gcpToken(ctx context.Context) (string, error) {
	req, _ := http.NewRequestWithContext(ctx, "GET", "http://metadata.google.internal/computeMetadata/v1/instance/service-accounts/default/token", nil)
	req.Header.Set("Metadata-Flavor", "Google")
	resp, err := (&http.Client{Timeout: 5 * time.Second}).Do(req)
	if err != nil {
		return "", errf(503, "הפעולה הזו עובדת רק בשרת של Google Cloud")
	}
	defer resp.Body.Close()
	var t struct {
		AccessToken string `json:"access_token"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&t); err != nil || t.AccessToken == "" {
		return "", errf(503, "אין הרשאה מהשרת ל-Google Cloud")
	}
	return t.AccessToken, nil
}

func ttsCall(ctx context.Context, tok, method, url string, body any, out any) error {
	var rd io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	}
	req, _ := http.NewRequestWithContext(ctx, method, url, rd)
	req.Header.Set("Authorization", "Bearer "+tok)
	req.Header.Set("Content-Type", "application/json")
	resp, err := ttsClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if resp.StatusCode >= 300 {
		msg := string(raw)
		var e struct {
			Error struct {
				Message string `json:"message"`
			} `json:"error"`
		}
		if json.Unmarshal(raw, &e) == nil && e.Error.Message != "" {
			msg = e.Error.Message
		}
		if resp.StatusCode == 403 && (strings.Contains(msg, "has not been used") || strings.Contains(msg, "is disabled")) {
			return errf(400, "צריך להפעיל את Cloud Text-to-Speech API בפרויקט ב-Google Cloud")
		}
		return fmt.Errorf("tts %d: %s", resp.StatusCode, msg)
	}
	return json.Unmarshal(raw, out)
}

type ttsVoice struct {
	Name   string `json:"name"`
	Gender string `json:"gender"`
	Tier   string `json:"tier"`
}

func voiceTier(name string) (string, int) {
	switch {
	case strings.Contains(name, "Chirp3-HD"):
		return "Chirp 3 HD (הכי טבעי)", 0
	case strings.Contains(name, "Chirp-HD"):
		return "Chirp HD", 1
	case strings.Contains(name, "Neural2"):
		return "Neural2", 2
	case strings.Contains(name, "Wavenet"):
		return "WaveNet", 3
	}
	return "Standard", 4
}

// Chirp 3 HD female voices that sound warm and young, in the order we like them for ביטי.
var bitiVoicePref = []string{"Aoede", "Leda", "Kore", "Zephyr", "Autonoe", "Despina", "Callirrhoe", "Erinome"}

func voiceRank(v ttsVoice) int {
	_, t := voiceTier(v.Name)
	r := t * 100
	if v.Gender != "FEMALE" {
		r += 50
	}
	for i, p := range bitiVoicePref {
		if strings.HasSuffix(v.Name, "-"+p) {
			return r + i
		}
	}
	return r + 20
}

func listHebrewVoices(ctx context.Context, tok string) ([]ttsVoice, error) {
	var out struct {
		Voices []struct {
			Name       string `json:"name"`
			SsmlGender string `json:"ssmlGender"`
		} `json:"voices"`
	}
	if err := ttsCall(ctx, tok, "GET", "https://texttospeech.googleapis.com/v1/voices?languageCode=he-IL", nil, &out); err != nil {
		return nil, err
	}
	vs := []ttsVoice{}
	for _, v := range out.Voices {
		tier, _ := voiceTier(v.Name)
		vs = append(vs, ttsVoice{v.Name, v.SsmlGender, tier})
	}
	sort.SliceStable(vs, func(i, j int) bool { return voiceRank(vs[i]) < voiceRank(vs[j]) })
	return vs, nil
}

func synthesize(ctx context.Context, tok, voice, text string) ([]byte, error) {
	audio := map[string]any{"audioEncoding": "MP3", "sampleRateHertz": 24000}
	if !strings.Contains(voice, "Chirp") {
		audio["speakingRate"] = 1.03
		audio["effectsProfileId"] = []string{"handset-class-device"}
	}
	var out struct {
		AudioContent string `json:"audioContent"`
	}
	err := ttsCall(ctx, tok, "POST", "https://texttospeech.googleapis.com/v1/text:synthesize", map[string]any{
		"input":       map[string]string{"text": text},
		"voice":       map[string]string{"languageCode": "he-IL", "name": voice},
		"audioConfig": audio,
	}, &out)
	if err != nil {
		return nil, err
	}
	return base64.StdEncoding.DecodeString(out.AudioContent)
}

func (a *App) voiceRoutes(m *http.ServeMux) {
	m.HandleFunc("GET /api/biti/voice", a.h(a.apiVoiceList))
	m.HandleFunc("GET /api/biti/voice/{id}", a.apiVoiceClip)
	g := func(pattern string, fn handlerFunc) { m.HandleFunc(pattern, a.h(a.adminOnly(fn))) }
	g("GET /admin/api/biti/voice", a.admVoice)
	g("POST /admin/api/biti/voice", a.admVoiceMake)
}

func (a *App) apiVoiceList(w http.ResponseWriter, r *http.Request) (any, error) {
	rows, err := a.DB.QueryContext(r.Context(), "select id, kind, extract(epoch from created_at)::bigint from biti_voice order by id")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string][]string{}
	for rows.Next() {
		var id, kind string
		var at int64
		if err := rows.Scan(&id, &kind, &at); err != nil {
			return nil, err
		}
		out[kind] = append(out[kind], fmt.Sprintf("/api/biti/voice/%s?v=%d", id, at))
	}
	w.Header().Set("Cache-Control", "public, max-age=300")
	return map[string]any{"clips": out}, rows.Err()
}

func (a *App) apiVoiceClip(w http.ResponseWriter, r *http.Request) {
	var audio []byte
	var at time.Time
	err := a.DB.QueryRowContext(r.Context(), "select audio, created_at from biti_voice where id=$1", r.PathValue("id")).Scan(&audio, &at)
	if errors.Is(err, sql.ErrNoRows) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		http.Error(w, "error", 500)
		return
	}
	w.Header().Set("Content-Type", "audio/mpeg")
	w.Header().Set("Cache-Control", "public, max-age=86400")
	http.ServeContent(w, r, r.PathValue("id")+".mp3", at, bytes.NewReader(audio))
}

func (a *App) admVoice(w http.ResponseWriter, r *http.Request) (any, error) {
	type clip struct {
		ID      string    `json:"id"`
		Kind    string    `json:"kind"`
		Text    string    `json:"text"`
		Voice   string    `json:"voice"`
		Size    int       `json:"size"`
		Created time.Time `json:"created_at"`
	}
	have := map[string]clip{}
	rows, err := a.DB.QueryContext(r.Context(), "select id, kind, text, voice, length(audio), created_at from biti_voice")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var c clip
		if err := rows.Scan(&c.ID, &c.Kind, &c.Text, &c.Voice, &c.Size, &c.Created); err != nil {
			return nil, err
		}
		have[c.ID] = c
	}
	clips := []clip{}
	for _, l := range bitiLines {
		c, ok := have[l.ID]
		if !ok || c.Text != l.Text {
			c = clip{ID: l.ID, Kind: l.Kind, Text: l.Text, Voice: c.Voice}
			if ok {
				c.Size = -1 // made from an older text
			}
		}
		clips = append(clips, c)
	}
	out := map[string]any{"clips": clips}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	if tok, err := gcpToken(ctx); err != nil {
		out["voices_error"] = err.Error()
	} else if vs, err := listHebrewVoices(ctx, tok); err != nil {
		out["voices_error"] = err.Error()
	} else {
		out["voices"] = vs
	}
	return out, nil
}

func (a *App) admVoiceMake(w http.ResponseWriter, r *http.Request) (any, error) {
	var in struct {
		Voice string `json:"voice"`
		ID    string `json:"id"`
	}
	if err := readJSON(r, &in); err != nil {
		return nil, err
	}
	_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(4 * time.Minute))
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 3*time.Minute)
	defer cancel()
	tok, err := gcpToken(ctx)
	if err != nil {
		return nil, err
	}
	voice := strings.TrimSpace(in.Voice)
	if voice == "" {
		vs, err := listHebrewVoices(ctx, tok)
		if err != nil {
			return nil, err
		}
		if len(vs) == 0 {
			return nil, errf(400, "לא נמצא קול בעברית")
		}
		voice = vs[0].Name
	}
	if !strings.HasPrefix(voice, "he-IL-") || len(voice) > 60 {
		return nil, errf(400, "קול לא תקין")
	}
	made := 0
	for _, l := range bitiLines {
		if in.ID != "" && l.ID != in.ID {
			continue
		}
		audio, err := synthesize(ctx, tok, voice, l.Text)
		if err != nil {
			return nil, err
		}
		if _, err := a.DB.ExecContext(ctx, `insert into biti_voice (id, kind, text, voice, audio) values ($1,$2,$3,$4,$5)
			on conflict (id) do update set kind=excluded.kind, text=excluded.text, voice=excluded.voice, audio=excluded.audio, created_at=now()`,
			l.ID, l.Kind, l.Text, voice, audio); err != nil {
			return nil, err
		}
		made++
	}
	// clips whose line was removed from the script go away
	ids := make([]string, 0, len(bitiLines))
	for _, l := range bitiLines {
		ids = append(ids, l.ID)
	}
	_, _ = a.DB.ExecContext(ctx, "delete from biti_voice where not (id = any($1))", pq.Array(ids))
	return map[string]any{"made": made, "voice": voice}, nil
}
