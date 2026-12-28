import { Code, ConnectError, createClient, type Interceptor, type Transport } from '@connectrpc/connect'
import { createConnectTransport } from '@connectrpc/connect-web'
import { QueryCache, QueryClient } from '@tanstack/react-query'
import { HistoryService } from '../gen/canaryguard/v1/history_pb.ts'
import { sentence } from './format.ts'

export const signedOut = new EventTarget()

const watchSession: Interceptor = (next) => async (req) => {
  try {
    return await next(req)
  } catch (e) {
    if (ConnectError.from(e).code === Code.Unauthenticated && req.method.name !== 'Login') signedOut.dispatchEvent(new Event('out'))
    throw e
  }
}

export function realTransport(): Transport {
  return createConnectTransport({ baseUrl: location.origin, useBinaryFormat: true, interceptors: [watchSession] })
}

export function historyClient(transport: Transport) {
  return createClient(HistoryService, transport)
}

/** Повторять есть смысл только то, что могло не получиться случайно. */
const passing = new Set([Code.Unavailable, Code.DeadlineExceeded, Code.Unknown, Code.Internal, Code.Aborted])

export function newQueryClient(): QueryClient {
  return new QueryClient({
    queryCache: new QueryCache(),
    defaultOptions: {
      queries: {
        staleTime: 5000,
        retry: (n, error) => n < 2 && passing.has(ConnectError.from(error).code),
        refetchOnWindowFocus: true,
      },
      mutations: { retry: false },
    },
  })
}

export function errorText(error: unknown): string {
  const e = ConnectError.from(error)
  switch (e.code) {
    case Code.PermissionDenied:
      return `You are not allowed to do this. ${sentence(e.rawMessage)}`
    case Code.Unavailable:
    case Code.Unknown:
      return 'The server does not answer. Check the connection, we keep trying.'
    case Code.Internal:
      return 'Something broke on the server. Try again, and if it repeats, look in the service log.'
    default:
      return sentence(e.rawMessage)
  }
}
