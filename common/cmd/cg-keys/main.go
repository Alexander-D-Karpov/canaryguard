package main

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"fmt"
	"log"
)

func main() {
	public, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println("# Адрес, по которому открывают интерфейс. Он попадает в ссылки уведомлений, а с https")
	fmt.Println("# cookie входа получает признак Secure.")
	fmt.Println("PUBLIC_URL=http://localhost:8090")
	fmt.Println("WEB_PORT=8090")
	fmt.Println("# Токены: закрытый ключ нужен control и scheduler, открытый всем.")
	fmt.Printf("TOKEN_PRIVATE_KEY=%s\n", encode(private.Seed()))
	fmt.Printf("TOKEN_PUBLIC_KEY=%s\n", encode(public))
	fmt.Println("# Без SEAL_KEY секреты в базе не прочитать. Храните копию отдельно от неё.")
	fmt.Printf("SEAL_KEY=%s\n", encode(random(32)))
	fmt.Printf("SERVICE_TOKEN=%s\n", rand.Text())
	fmt.Println("# Вход в интерфейс.")
	fmt.Println("ADMIN_LOGIN=admin")
	fmt.Printf("ADMIN_PASSWORD=%s\n", rand.Text())
	fmt.Println("# Базы и хранилище файлов.")
	for _, name := range []string{
		"POSTGRES_PASSWORD", "CONTROL_DB_PASSWORD", "SCHEDULER_DB_PASSWORD",
		"NOTIFIER_DB_PASSWORD", "HISTORY_DB_PASSWORD", "S3_ACCESS_KEY", "S3_SECRET_KEY",
	} {
		fmt.Printf("%s=%s\n", name, rand.Text())
	}
}

func encode(b []byte) string { return base64.StdEncoding.EncodeToString(b) }

func random(n int) []byte {
	b := make([]byte, n)
	rand.Read(b)
	return b
}
