import 'dart:convert';
import 'dart:io';

import 'package:flutter_test/flutter_test.dart';
import 'package:seatd_client/seatd_client.dart';
import 'package:seatd_waiter/data/waiter_gateway.dart';
import 'package:seatd_waiter/domain/waiter_models.dart';

const _session = WaiterSession(
  credential: 'waiter-credential',
  deviceId: demoDeviceId,
  organisationId: demoOrganisationId,
  locationId: demoLocationId,
  deviceName: 'Waiter',
  heartbeatIntervalSeconds: 60,
);

/// Stands in for the API and realtime service. Like the production API, it
/// rejects requests that claim an actor or device through headers.
class _ProductionLikeServer {
  _ProductionLikeServer._(this._server);

  static Future<_ProductionLikeServer> start() async {
    final server = _ProductionLikeServer._(
      await HttpServer.bind(InternetAddress.loopbackIPv4, 0),
    );
    server._server.listen(server._handle);
    return server;
  }

  final HttpServer _server;
  final requests = <({String path, Map<String, String?> headers})>[];

  Uri get baseUrl => Uri.parse('http://127.0.0.1:${_server.port}');

  Future<void> stop() => _server.close(force: true);

  Future<void> _handle(HttpRequest request) async {
    final path = request.uri.path;
    requests.add((
      path: path,
      headers: {
        for (final name in const [
          'Authorization',
          'X-Seatd-Organisation-ID',
          'X-Seatd-Location-ID',
          'X-Seatd-Actor-Ref',
          'X-Seatd-Device-ID',
        ])
          name: request.headers.value(name),
      },
    ));
    if (request.headers.value('X-Seatd-Actor-Ref') != null ||
        request.headers.value('X-Seatd-Device-ID') != null) {
      await _respond(request, HttpStatus.badRequest, {
        'error': {
          'code': 'validation_failed',
          'message': 'client-supplied identity headers are not accepted',
        },
      });
      return;
    }
    if (path == realtimeEndpoint) {
      final socket = await WebSocketTransformer.upgrade(request);
      await socket.close();
      return;
    }
    await _respond(request, HttpStatus.ok, switch (path) {
      deviceHeartbeatEndpoint => {
        'id': demoDeviceId,
        'organisationId': demoOrganisationId,
        'locationId': demoLocationId,
        'deviceType': 'waiter_mobile',
        'platform': 'flutter',
        'appVersion': '0.1.0',
        'trustState': 'trusted',
        'registeredAt': '2026-08-30T10:00:00Z',
        'heartbeatIntervalSeconds': 60,
      },
      floorsEndpoint => {
        'floors': [
          {
            'id': 'floor-1',
            'slug': 'ground',
            'name': 'Ground Floor',
            'sortOrder': 0,
            'canvas': <String, Object?>{},
            'version': 1,
          },
        ],
      },
      '/v1/floors/floor-1/zones' => {'zones': <Object?>[]},
      locationSnapshotEndpoint => {
        'organisationId': demoOrganisationId,
        'locationId': demoLocationId,
        'cursor': 'cursor-1',
        'tables': <Object?>[],
        'assists': <Object?>[],
      },
      syncEventsEndpoint => {'events': <Object?>[], 'cursor': 'cursor-1'},
      _ => <String, Object?>{},
    });
  }

  Future<void> _respond(
    HttpRequest request,
    int status,
    Map<String, Object?> body,
  ) async {
    request.response
      ..statusCode = status
      ..headers.contentType = ContentType.json
      ..write(jsonEncode(body));
    await request.response.close();
  }
}

void main() {
  late _ProductionLikeServer server;
  late SeatdHttpWaiterGateway gateway;

  setUp(() async {
    server = await _ProductionLikeServer.start();
    gateway = SeatdHttpWaiterGateway(
      apiBaseUrl: server.baseUrl,
      realtimeBaseUrl: server.baseUrl,
    )..session = _session;
  });

  tearDown(() => server.stop());

  void expectCredentialOnlyIdentity() {
    expect(server.requests, isNotEmpty);
    for (final request in server.requests) {
      expect(request.headers, {
        'Authorization': 'Bearer waiter-credential',
        'X-Seatd-Organisation-ID': demoOrganisationId,
        'X-Seatd-Location-ID': demoLocationId,
        'X-Seatd-Actor-Ref': null,
        'X-Seatd-Device-ID': null,
      }, reason: request.path);
    }
  }

  test('loads the floor without claiming an identity in headers', () async {
    await gateway.heartbeat(_session);
    final floors = await gateway.listFloors();
    await gateway.listZones(floors.single.id);
    await gateway.getSnapshot(_session);
    await gateway.listEvents(_session, 'cursor-1');

    expect(floors.single.name, 'Ground Floor');
    expectCredentialOnlyIdentity();
  });

  for (final type in CommandType.values) {
    test('submits ${type.name} without claiming an identity', () async {
      await gateway.submitCommand(
        WaiterCommand(
          id: 'command-1',
          type: type,
          entityId: 'entity-1',
          payload: const {},
          expectedVersion: 1,
          createdAt: DateTime.utc(2026, 8, 30),
        ),
      );

      expectCredentialOnlyIdentity();
    });
  }

  test('connects to realtime without claiming an identity', () async {
    await gateway.realtimeMessages(_session).drain<void>();

    expectCredentialOnlyIdentity();
  });
}
