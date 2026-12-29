import 'dart:async';
import 'dart:convert';

import 'package:flutter/widgets.dart';
import 'package:flutter_secure_storage/flutter_secure_storage.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:http/http.dart' as http;
import 'package:http/testing.dart';
import 'package:seatd_client/seatd_client.dart';
import 'package:seatd_display/main.dart';

const testOrganisationId = '11111111-1111-1111-1111-111111111111';
const testLocationId = '22222222-2222-2222-2222-222222222222';

void main() {
  testWidgets('renders pairing screen before credential exists', (
    tester,
  ) async {
    await tester.pumpWidget(
      SeatdDisplayApp(
        gateway: DemoDisplayGateway(),
        store: MemoryDisplayStore(),
      ),
    );
    await tester.pump();

    expect(find.text('Seatd Display'), findsOneWidget);
    expect(find.text('Pair display'), findsOneWidget);
  });

  testWidgets('renders cached display state when credential exists', (
    tester,
  ) async {
    final store = MemoryDisplayStore(
      credential: 'demo-credential',
      snapshot: CachedSnapshot(
        receivedAt: DateTime.now(),
        snapshot: LocationSnapshotResponse(
          organisationId: testOrganisationId,
          locationId: testLocationId,
          cursor: 'test',
          tables: [
            TableState(
              table: const SeatdTable(
                id: '55555555-5555-5555-5555-555555555551',
                floorId: '33333333-3333-3333-3333-333333333333',
                zoneId: '44444444-4444-4444-4444-444444444441',
                label: 'T1',
                capacityLabel: '4',
                shape: 'rectangle',
                geometry: {},
                version: 1,
              ),
              occupancy: Occupancy(
                status: 'available',
                version: 1,
                updatedAt: DateTime.now().toUtc().toIso8601String(),
              ),
            ),
          ],
          assists: const [],
        ),
      ),
    );

    await tester.pumpWidget(
      SeatdDisplayApp(gateway: DemoDisplayGateway(), store: store),
    );
    await tester.pumpAndSettle();

    expect(find.text('Available'), findsWidgets);
    expect(find.text('T1'), findsOneWidget);
  });

  group('restart', () {
    final firstRun = DateTime(2026, 1, 2, 9, 15);

    // Uses the real store, so the received time has to survive being saved.
    Future<void> start(
      WidgetTester tester, {
      required DisplayGateway gateway,
      required DateTime Function() now,
    }) async {
      await tester.pumpWidget(
        SeatdDisplayApp(
          key: UniqueKey(),
          gateway: gateway,
          store: const SecureDisplayStore(),
          now: now,
        ),
      );
      await tester.pumpAndSettle();
    }

    setUp(() {
      FlutterSecureStorage.setMockInitialValues({
        'seatd.display.credential': 'demo-credential',
      });
    });

    testWidgets('while offline keeps the original received time', (
      tester,
    ) async {
      await start(tester, gateway: DemoDisplayGateway(), now: () => firstRun);
      expect(find.text('Live'), findsOneWidget);
      expect(find.text('Updated 09:15'), findsOneWidget);

      await start(
        tester,
        gateway: OfflineGateway(),
        now: () => firstRun.add(const Duration(hours: 2)),
      );

      expect(find.text('T1'), findsOneWidget);
      expect(find.text('Offline'), findsOneWidget);
      expect(find.text('Offline: showing last known data'), findsOneWidget);
      expect(find.text('Updated 09:15'), findsOneWidget);
    });

    testWidgets('while offline on a later day shows the date', (tester) async {
      await start(tester, gateway: DemoDisplayGateway(), now: () => firstRun);
      await start(
        tester,
        gateway: OfflineGateway(),
        now: () => firstRun.add(const Duration(days: 1)),
      );

      expect(find.text('Updated 2026-01-02 09:15'), findsOneWidget);
    });

    testWidgets('while online shows the old time until new data arrives', (
      tester,
    ) async {
      await start(tester, gateway: DemoDisplayGateway(), now: () => firstRun);

      final gateway = WaitingGateway();
      await start(
        tester,
        gateway: gateway,
        now: () => firstRun.add(const Duration(hours: 2)),
      );
      expect(find.text('Live'), findsNothing);
      expect(find.text('Updated 09:15'), findsOneWidget);

      gateway.release.complete();
      await tester.pumpAndSettle();
      expect(find.text('Live'), findsOneWidget);
      expect(find.text('Updated 11:15'), findsOneWidget);
    });

    testWidgets('with data saved before times were recorded says so', (
      tester,
    ) async {
      FlutterSecureStorage.setMockInitialValues({
        'seatd.display.credential': 'demo-credential',
        'seatd.display.snapshot': jsonEncode({
          'organisationId': testOrganisationId,
          'locationId': testLocationId,
          'cursor': 'test',
          'tables': <Object?>[],
          'assists': <Object?>[],
        }),
      });
      await start(tester, gateway: OfflineGateway(), now: () => firstRun);

      expect(find.text('Offline'), findsOneWidget);
      expect(find.text('Update time unknown'), findsOneWidget);
    });
  });

  testWidgets('turns stale when syncing stops without an error', (
    tester,
  ) async {
    var now = DateTime(2026, 1, 2, 9, 15);
    final gateway = WaitingGateway()..release.complete();
    await tester.pumpWidget(
      SeatdDisplayApp(
        gateway: gateway,
        store: MemoryDisplayStore(credential: 'demo-credential'),
        now: () => now,
      ),
    );
    await tester.pumpAndSettle();
    expect(find.text('Live'), findsOneWidget);

    gateway.release = Completer<void>();
    now = now.add(syncInterval);
    await tester.pump(syncInterval);
    expect(find.text('Live'), findsOneWidget);

    now = now.add(const Duration(seconds: 60));
    await tester.pump(syncInterval);
    expect(find.text('Stale'), findsOneWidget);
    expect(find.text('Not updating: showing last known data'), findsOneWidget);
    expect(find.text('Updated 09:15'), findsOneWidget);
  });

  for (final endpoint in [deviceHeartbeatEndpoint, displaySnapshotEndpoint]) {
    testWidgets('syncs again after a request to $endpoint hangs', (
      tester,
    ) async {
      var hanging = true;
      final client = MockClient((request) {
        if (hanging && request.url.path == endpoint) {
          return Completer<http.Response>().future;
        }
        return Future.value(
          http.Response(
            jsonEncode(
              request.url.path == deviceHeartbeatEndpoint
                  ? _deviceJson
                  : _snapshotJson,
            ),
            200,
          ),
        );
      });
      await tester.pumpWidget(
        SeatdDisplayApp(
          gateway: SeatdHttpDisplayGateway(
            baseUrl: Uri.parse('https://seatd.test'),
            client: client,
          ),
          store: MemoryDisplayStore(credential: 'demo-credential'),
        ),
      );
      await tester.pump();
      expect(find.text('No sync yet'), findsOneWidget);

      hanging = false;
      await tester.pump(syncInterval);
      await tester.pumpAndSettle();
      expect(find.text('Live'), findsOneWidget);
    });
  }

  test('data stamped well in the future is stale', () {
    final now = DateTime(2026, 1, 2, 9, 15);
    expect(isStale(now.add(const Duration(hours: 1)), now), isTrue);
    expect(isStale(now.add(const Duration(seconds: 1)), now), isFalse);
  });
}

const _deviceJson = {
  'id': '66666666-6666-6666-6666-666666666666',
  'organisationId': testOrganisationId,
  'locationId': testLocationId,
  'name': 'Test display',
  'deviceType': 'display',
  'platform': 'android',
  'appVersion': displayAppVersion,
  'trustState': 'trusted',
  'registeredAt': '2026-01-02T09:15:00Z',
  'heartbeatIntervalSeconds': 60,
};

const _snapshotJson = {
  'organisationId': testOrganisationId,
  'locationId': testLocationId,
  'cursor': 'test',
  'tables': <Object?>[],
  'assists': <Object?>[],
};

class OfflineGateway extends DemoDisplayGateway {
  @override
  Future<Device> heartbeat(String credential) async =>
      throw StateError('offline');
}

/// Answers only once [release] completes.
class WaitingGateway extends DemoDisplayGateway {
  Completer<void> release = Completer<void>();

  @override
  Future<Device> heartbeat(String credential) async {
    await release.future;
    return super.heartbeat(credential);
  }
}

class MemoryDisplayStore implements DisplayStore {
  MemoryDisplayStore({String? credential, CachedSnapshot? snapshot})
    : _credential = credential,
      _snapshot = snapshot;

  String? _credential;
  CachedSnapshot? _snapshot;

  @override
  Future<String?> readCredential() async => _credential;

  @override
  Future<void> writeCredential(String credential) async {
    _credential = credential;
  }

  @override
  Future<CachedSnapshot?> readSnapshot() async => _snapshot;

  @override
  Future<void> writeSnapshot(CachedSnapshot snapshot) async {
    _snapshot = snapshot;
  }
}
