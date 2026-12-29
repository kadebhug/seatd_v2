import 'package:audioplayers/audioplayers.dart';
import 'package:flutter/foundation.dart';
import 'package:vibration/vibration.dart';

/// Gets a waiter's attention when a guest asks for something.
abstract interface class AssistAlerter {
  Future<void> alert();
}

/// Plays a chime and vibrates. The chime follows the phone's notification
/// volume on Android and the silent switch on iOS.
class DeviceAssistAlerter implements AssistAlerter {
  AudioPlayer? _player;

  @override
  Future<void> alert() async {
    // A device without a speaker or a vibrator still gets the other one.
    await Future.wait([_attempt(_chime), _attempt(_vibrate)]);
  }

  Future<void> _chime() async {
    var player = _player;
    if (player == null) {
      player = _player = AudioPlayer();
      await player.setAudioContext(
        AudioContext(
          android: const AudioContextAndroid(
            contentType: AndroidContentType.sonification,
            usageType: AndroidUsageType.notification,
            audioFocus: AndroidAudioFocus.gainTransientMayDuck,
          ),
          iOS: AudioContextIOS(category: AVAudioSessionCategory.ambient),
        ),
      );
      await player.setReleaseMode(ReleaseMode.stop);
    }
    await player.stop();
    await player.play(AssetSource('sounds/guest_request.wav'));
  }

  Future<void> _vibrate() async {
    if (await Vibration.hasVibrator()) {
      await Vibration.vibrate(pattern: const [0, 300, 150, 300]);
    }
  }

  Future<void> _attempt(Future<void> Function() action) async {
    try {
      await action();
    } catch (error) {
      debugPrint('Guest request alert failed: $error');
    }
  }
}
