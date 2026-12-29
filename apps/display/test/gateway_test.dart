import 'dart:async';
import 'dart:io';

import 'package:flutter_test/flutter_test.dart';
import 'package:seatd_display/main.dart';

// Talks to a real local server, so this file must not start the widget test
// binding, which replaces the HTTP client.
void main() {
  late ServerSocket server;
  late Completer<void> connectionClosed;
  late String reply;

  setUp(() async {
    connectionClosed = Completer<void>();
    server = await ServerSocket.bind(InternetAddress.loopbackIPv4, 0);
    server.listen((socket) {
      var replied = false;
      void closed() {
        if (!connectionClosed.isCompleted) connectionClosed.complete();
        socket.destroy();
      }

      socket.listen(
        (_) {
          if (!replied) socket.write(reply);
          replied = true;
        },
        onDone: closed,
        onError: (_) => closed(),
      );
    });
  });

  tearDown(() => server.close());

  SeatdHttpDisplayGateway gateway() => SeatdHttpDisplayGateway(
    baseUrl: Uri.parse('http://127.0.0.1:${server.port}'),
    requestTimeout: const Duration(milliseconds: 300),
  );

  final calls = <String, Future<Object?> Function(DisplayGateway)>{
    'pair': (gateway) => gateway.pair('ABC123'),
    'heartbeat': (gateway) => gateway.heartbeat('credential'),
    'loadSnapshot': (gateway) => gateway.loadSnapshot('credential'),
  };
  final stalls = {
    'never answers': '',
    'stops partway through its answer':
        'HTTP/1.1 200 OK\r\nContent-Length: 100\r\n\r\n{',
  };

  for (final call in calls.entries) {
    for (final stall in stalls.entries) {
      test('${call.key} gives up when the server ${stall.key}', () async {
        reply = stall.value;
        await expectLater(
          call.value(gateway()),
          throwsA(isA<TimeoutException>()),
        );
        await connectionClosed.future.timeout(const Duration(seconds: 5));
      });
    }
  }
}
