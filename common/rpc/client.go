package rpc

import (
	"context"
	"net/http"
	"time"

	"connectrpc.com/connect/v2"
	"connectrpc.com/connect/v2/connecthttp"
)

// Internal возвращает клиент к соседнему сервису: gRPC без TLS с сервисным
// токеном. Один клиент годится для всех сервисов на этом адресе.
func Internal(baseURL, serviceToken string) *connect.Client {
	var protocols http.Protocols
	protocols.SetUnencryptedHTTP2(true)
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Protocols = &protocols
	transport.HTTP2 = Pings
	return connect.NewClient(
		connecthttp.NewTransport(&http.Client{Transport: transport}, baseURL, connecthttp.WithGRPC()),
		bearer(serviceToken),
	)
}

// Pings замечает соединение, которое умерло молча: пропала сеть, исчез контейнер.
// Без них HTTP/2 держит его минутами, и каждый повтор попадает туда же.
var Pings = &http.HTTP2Config{SendPingTimeout: 10 * time.Second, PingTimeout: 5 * time.Second}

// External возвращает клиент, который ходит на платформу снаружи, через nginx.
// credential это API-ключ или токен запуска. Предел времени задавайте через
// контекст вызова. Для WatchRun добавьте connecthttp.WithWebSocket.
func External(httpClient *http.Client, baseURL, credential string, opts ...connecthttp.Option) *connect.Client {
	return connect.NewClient(connecthttp.NewTransport(httpClient, baseURL, opts...), bearer(credential))
}

func bearer(token string) connect.ClientInterceptor {
	return func(next connect.ClientFunc) connect.ClientFunc {
		return func(ctx context.Context, spec connect.Spec) (connect.ClientStream, error) {
			if info, ok := connect.CallInfoForClientContext(ctx); ok {
				info.RequestHeader().Set("Authorization", "Bearer "+token)
			}
			return next(ctx, spec)
		}
	}
}
